package main

import (
	"bytes"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"unicode"
	"unicode/utf8"
)

type accountBackupRecord struct {
	ID       string `json:"id"`
	Role     string `json:"role"`
	Username string `json:"username"`
	Salt     string `json:"salt"`
	Hash     string `json:"hash"`
}

type accountsBackup struct {
	Primary  accountBackupRecord   `json:"primary"`
	Accounts []accountBackupRecord `json:"accounts"`
}

func accountBackupEntry(a account) accountBackupRecord {
	return accountBackupRecord{
		ID: a.ID, Role: a.Role, Username: a.Username,
		Salt: base64.StdEncoding.EncodeToString(a.Salt),
		Hash: base64.StdEncoding.EncodeToString(a.Hash),
	}
}

func exportAccounts(dir string) ([]byte, error) {
	book, err := loadAccounts(dir)
	if err != nil {
		return nil, err
	}
	if err := validateAccountBackup(book); err != nil {
		return nil, err
	}
	backup := accountsBackup{
		Primary:  accountBackupEntry(book.primary()),
		Accounts: make([]accountBackupRecord, len(book.Accounts)),
	}
	for i, a := range book.Accounts {
		backup.Accounts[i] = accountBackupEntry(a)
	}
	return json.Marshal(backup)
}

// Archive objects require exact field names. Duplicate keys are ambiguous
// and the default JSON struct decoder would silently accept them.
func decodeAccountBackupObject(raw []byte, fields map[string]any, optional ...string) error {
	d := json.NewDecoder(bytes.NewReader(raw))
	first, err := d.Token()
	if err != nil || first != json.Delim('{') {
		return errors.New("expected an account backup object")
	}
	for d.More() {
		key, err := d.Token()
		if err != nil {
			return err
		}
		name, _ := key.(string)
		dst, ok := fields[name]
		if !ok {
			return errors.New("unknown or repeated account backup field")
		}
		delete(fields, name)
		if err := d.Decode(dst); err != nil {
			return err
		}
	}
	if _, err := d.Token(); err != nil {
		return err
	}
	for _, name := range optional {
		delete(fields, name)
	}
	if len(fields) != 0 {
		return errors.New("missing account backup field")
	}
	if _, err := d.Token(); err != io.EOF {
		return errors.New("unexpected data after account backup object")
	}
	return nil
}

func parseAccountBackupEntry(raw json.RawMessage) (account, error) {
	var entry accountBackupRecord
	if err := decodeAccountBackupObject(raw, map[string]any{
		"id": &entry.ID, "role": &entry.Role, "username": &entry.Username,
		"salt": &entry.Salt, "hash": &entry.Hash,
	}); err != nil {
		return account{}, err
	}
	salt, err := base64.StdEncoding.DecodeString(entry.Salt)
	if err != nil || base64.StdEncoding.EncodeToString(salt) != entry.Salt {
		return account{}, errors.New("invalid account backup salt")
	}
	hash, err := base64.StdEncoding.DecodeString(entry.Hash)
	if err != nil || base64.StdEncoding.EncodeToString(hash) != entry.Hash {
		return account{}, errors.New("invalid account backup hash")
	}
	return account{entry.ID, entry.Role, credential{Username: entry.Username, Salt: salt, Hash: hash}}, nil
}

func parseAccountBackup(raw []byte) (*accountBook, error) {
	if !utf8.Valid(raw) {
		return nil, errors.New("invalid UTF-8 in account backup")
	}
	var primaryRaw, secondary json.RawMessage
	if err := decodeAccountBackupObject(raw, map[string]any{"primary": &primaryRaw, "accounts": &secondary}); err != nil {
		return nil, err
	}
	primary, err := parseAccountBackupEntry(primaryRaw)
	if err != nil {
		return nil, err
	}
	if primary.ID != primaryID || primary.Role != administrator {
		return nil, errors.New("invalid primary account")
	}
	d := json.NewDecoder(bytes.NewReader(secondary))
	first, err := d.Token()
	if err != nil || first != json.Delim('[') {
		return nil, errors.New("invalid account list")
	}
	book := &accountBook{credential: primary.credential}
	for d.More() {
		var entry json.RawMessage
		if err := d.Decode(&entry); err != nil {
			return nil, err
		}
		a, err := parseAccountBackupEntry(entry)
		if err != nil {
			return nil, fmt.Errorf("invalid account %d: %w", len(book.Accounts)+1, err)
		}
		book.Accounts = append(book.Accounts, a)
	}
	if _, err := d.Token(); err != nil {
		return nil, err
	}
	if err := validateAccountBackup(book); err != nil {
		return nil, err
	}
	return book, nil
}

// Match the Unicode equivalence used by strings.EqualFold for account lookup.
func foldedAccountName(name string) string {
	return strings.Map(func(r rune) rune {
		first := r
		for f := unicode.SimpleFold(r); f != r; f = unicode.SimpleFold(f) {
			first = min(first, f)
		}
		return first
	}, name)
}

// The web interface issues 24 random bytes encoded as unpadded base64url.
var accountBackupID = regexp.MustCompile(`^[A-Za-z0-9_-]{32}$`)

func validateAccountBackup(book *accountBook) error {
	if book == nil || !book.credential.validVerifier() || !validName(book.Username) {
		return errors.New("invalid primary account")
	}
	names := map[string]bool{foldedAccountName(book.Username): true}
	ids := map[string]bool{primaryID: true}
	for i, a := range book.Accounts {
		name := foldedAccountName(a.Username)
		if !accountBackupID.MatchString(a.ID) || ids[a.ID] || !loginName.MatchString(a.Username) || names[name] ||
			(a.Role != administrator && a.Role != moderator) || !a.credential.validVerifier() {
			return fmt.Errorf("invalid or duplicate account %d", i+1)
		}
		names[name] = true
		ids[a.ID] = true
	}
	return nil
}

const stagedBootstrap = ".restore-bootstrap"

func discardStagedBootstrap(dir string) error {
	if err := os.Remove(filepath.Join(dir, stagedBootstrap)); err != nil {
		if os.IsNotExist(err) {
			return nil
		}
		return err
	}
	return syncFolder(dir)
}

func (s *webServer) replaceAccounts(book *accountBook, rollback bool) error {
	if err := validateAccountBackup(book); err != nil {
		return err
	}
	if book.Configured != nil || book.ConfiguredUsername != "" || book.BootstrapRetired {
		return errors.New("archive contains local account settings")
	}
	// An in-progress login must finish before the session reset, including
	// when an archive contains exactly the same account verifiers.
	s.loginGate <- struct{}{}
	defer func() { <-s.loginGate }()
	lock, err := lockAccounts(s.authDir)
	if err != nil {
		return err
	}
	defer lock.Close()
	current, err := loadAccounts(s.authDir)
	if err != nil {
		return err
	}
	next := *book
	// Like time zones, panel preferences are local to this installation.
	next.Languages = current.Languages
	next.LoginTipsHidden = current.LoginTipsHidden
	next.Configured = current.Configured
	next.ConfiguredUsername = current.ConfiguredUsername
	if next.ConfiguredUsername == "" {
		next.ConfiguredUsername = current.Username
	}
	// Web cannot read the root-only bootstrap. A rename keeps its owner and
	// mode intact and protects it from init cleanup until the journal commits.
	active := filepath.Join(s.authDir, "bootstrap")
	staged := filepath.Join(s.authDir, stagedBootstrap)
	if rollback {
		_, err := os.Lstat(staged)
		if err != nil && !os.IsNotExist(err) {
			return err
		}
		next.BootstrapRetired = current.BootstrapRetired && os.IsNotExist(err)
	} else {
		next.BootstrapRetired = true
		if !current.BootstrapRetired {
			if err := os.Rename(active, staged); err == nil {
				if err = syncFolder(s.authDir); err != nil {
					return err
				}
			} else if !os.IsNotExist(err) {
				return err
			}
		}
	}
	if err := next.save(s.authDir); err != nil {
		return err
	}
	s.Lock()
	clear(s.sessions)
	s.Unlock()
	if err := syncFolder(s.authDir); err != nil {
		return err
	}
	if rollback {
		if err := os.Rename(staged, active); err == nil {
			return syncFolder(s.authDir)
		} else if !os.IsNotExist(err) {
			return err
		}
	}
	return nil
}
