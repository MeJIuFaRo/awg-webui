package main

import (
	"bytes"
	"crypto/aes"
	"crypto/cipher"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"syscall"
	"unicode/utf8"
)

const (
	administrator    = "administrator"
	moderator        = "moderator"
	primaryID        = "admin"
	minPasswordRunes = 8
)

// Only identities, never stored credentials, cross the HTTP boundary.
type identity struct {
	ID       string `json:"id"`
	Username string `json:"username"`
	Role     string `json:"role"`
}

type account struct {
	ID   string
	Role string
	credential
}

func (a account) public() identity { return identity{a.ID, a.Username, a.Role} }
func (a account) version() [32]byte {
	b, _ := json.Marshal(a)
	return sha256.Sum256(b)
}

func (c credential) matches(password string) bool {
	return subtle.ConstantTimeCompare(c.Hash, passwordHash(password, c.Salt)) == 1
}

func (c credential) validVerifier() bool {
	return len(c.Salt) == 16 && len(c.Hash) == 32
}

func newCredential(name, password string) credential {
	salt := randomBytes(16)
	return credential{Username: name, Salt: salt, Hash: passwordHash(password, salt)}
}

// The primary account has a stable ID and an implicit administrator role
// even when renamed at startup.
type accountBook struct {
	credential
	Accounts []account `json:",omitempty"`
	// Local preferences are keyed by stable ID and excluded from account.version().
	// An absent entry follows the panel default on each sign-in.
	Languages map[string]string `json:",omitempty"`
	// Remember the last applied WEB_PASSWORD verifier so a restart with an
	// unchanged environment cannot undo a password change made in the UI.
	Configured *credential `json:",omitempty"`
	// An archived primary name survives an unchanged local WEB_USERNAME.
	ConfiguredUsername string `json:",omitempty"`
	BootstrapRetired   bool   `json:",omitempty"`
}

func (b *accountBook) primary() account {
	return account{primaryID, administrator, b.credential}
}

func (b *accountBook) lookup(id string) (account, bool) {
	if id == primaryID {
		return b.primary(), true
	}
	for _, a := range b.Accounts {
		if a.ID == id {
			return a, true
		}
	}
	return account{}, false
}

func (b *accountBook) find(name string) (account, bool) {
	if strings.EqualFold(name, b.Username) {
		return b.primary(), true
	}
	for _, a := range b.Accounts {
		if strings.EqualFold(name, a.Username) {
			return a, true
		}
	}
	return account{}, false
}

func (b *accountBook) identities() []identity {
	list := make([]identity, 1, len(b.Accounts)+1)
	list[0] = b.primary().public()
	for _, a := range b.Accounts {
		list = append(list, a.public())
	}
	return list
}

var loginName = regexp.MustCompile(`^[\p{L}\p{Nd}_.-]{1,64}$`)

func validPassword(s string) bool {
	n := utf8.RuneCountInString(s)
	return n >= minPasswordRunes && n <= 256 && strings.TrimSpace(s) != "" && !strings.ContainsAny(s, "\x00\r\n")
}

func readAuthFile(dir, name string) ([]byte, error) {
	// Only read regular files directly under the account directory.
	f, err := os.OpenFile(filepath.Join(dir, name), os.O_RDONLY|syscall.O_NOFOLLOW|syscall.O_NONBLOCK, 0)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	info, err := f.Stat()
	if err != nil || !info.Mode().IsRegular() {
		return nil, errors.New("invalid auth file")
	}
	return io.ReadAll(f)
}

func loadAccounts(dir string) (*accountBook, error) {
	raw, err := readAuthFile(dir, "admin.json")
	if err != nil {
		return nil, err
	}
	var b accountBook
	if err = json.Unmarshal(raw, &b); err != nil {
		return nil, err
	}
	if !b.credential.validVerifier() || !validName(b.Username) || (b.Configured != nil && !b.Configured.validVerifier()) {
		return nil, errors.New("invalid primary credential")
	}
	ids := map[string]bool{primaryID: true}
	for _, a := range b.Accounts {
		if a.ID == "" || ids[a.ID] || !a.credential.validVerifier() || !loginName.MatchString(a.Username) || (a.Role != administrator && a.Role != moderator) {
			return nil, errors.New("invalid account")
		}
		ids[a.ID] = true
	}
	return &b, nil
}

// Startup, password export and account changes share the same lock. Readers see either
// the previous complete file or the new one, without waiting on Argon2.
func lockAccounts(dir string) (*os.File, error) {
	f, err := os.Open(dir)
	if err != nil {
		return nil, err
	}
	if err = syscall.Flock(int(f.Fd()), syscall.LOCK_EX); err != nil {
		f.Close()
		return nil, err
	}
	return f, nil
}

func writeAuthFile(dir, name string, data []byte, appOwned bool) error {
	f, err := os.CreateTemp(dir, ".auth-*")
	if err != nil {
		return err
	}
	defer os.Remove(f.Name())
	if _, err = f.Write(data); err == nil && appOwned && os.Geteuid() == 0 {
		err = f.Chown(10001, 10001)
	}
	if err == nil {
		err = f.Sync()
	}
	if err = errors.Join(err, f.Close()); err != nil {
		return err
	}
	return os.Rename(f.Name(), filepath.Join(dir, name))
}

func (b *accountBook) save(dir string) error {
	raw, err := json.Marshal(b)
	if err != nil {
		return err
	}
	return writeAuthFile(dir, "admin.json", raw, true)
}

func initializeAccounts(dir, secretDir, user, pw string) error {
	if !validName(user) {
		return errors.New("invalid WEB_USERNAME")
	}
	lock, err := lockAccounts(dir)
	if err != nil {
		return err
	}
	defer lock.Close()
	b, err := loadAccounts(dir)
	if errors.Is(err, os.ErrNotExist) {
		b = &accountBook{}
		if pw == "" {
			initial := token()
			if err = saveBootstrap(dir, secretDir, []byte(initial)); err != nil {
				return err
			}
			b.credential = newCredential(user, initial)
		}
	} else if err != nil {
		return fmt.Errorf("read accounts: %w", err)
	}
	if b.ConfiguredUsername != user {
		for _, a := range b.Accounts {
			if strings.EqualFold(user, a.Username) {
				return errors.New("WEB_USERNAME conflicts with an existing account")
			}
		}
		b.Username = user
		b.ConfiguredUsername = user
	}
	if pw == "" {
		b.Configured = nil
	} else if b.Configured == nil || !b.Configured.matches(pw) {
		// The previous rule counted bytes. Preserve a matching legacy verifier
		// and remember it so subsequent restarts keep changes made in the UI.
		if len(b.Hash) == 0 || !b.matches(pw) {
			if utf8.RuneCountInString(pw) < minPasswordRunes {
				return fmt.Errorf("WEB_PASSWORD must contain at least %d characters", minPasswordRunes)
			}
			b.credential = newCredential(b.Username, pw)
		}
		applied := b.credential
		b.Configured = &applied
	}
	if pw == "" && !b.BootstrapRetired {
		if err := migrateBootstrap(dir, secretDir, b); err != nil {
			return err
		}
	}
	// Keep the initial login usable until the replacement is on disk.
	if err := b.save(dir); err != nil {
		return err
	}
	if b.BootstrapRetired {
		cleanRetiredBootstrap(dir)
		return nil
	}
	if pw != "" {
		return removeBootstrap(dir)
	}
	return nil
}

func removeBootstrap(dir string) error {
	err := os.Remove(filepath.Join(dir, "bootstrap"))
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	return err
}

func cleanRetiredBootstrap(dir string) {
	if err := removeBootstrap(dir); err != nil {
		// The committed account book has already disabled bootstrap access.
		log.Printf("remove retired bootstrap: %v", err)
	}
}

const (
	bootstrapKeyName = "auth-bootstrap.key"
	bootstrapFormat  = "awg-webui:bootstrap:v1\x00"
)

func bootstrapCipher(secretDir string, create bool) (cipher.AEAD, error) {
	key, err := readAuthFile(secretDir, bootstrapKeyName)
	if create && errors.Is(err, os.ErrNotExist) {
		key = randomBytes(32)
		err = writeAuthFile(secretDir, bootstrapKeyName, key, false)
	}
	if err != nil {
		return nil, err
	}
	if len(key) != 32 {
		return nil, errors.New("invalid bootstrap key")
	}
	block, err := aes.NewCipher(key)
	if err != nil {
		return nil, err
	}
	return cipher.NewGCMWithRandomNonce(block)
}

func saveBootstrap(dir, secretDir string, password []byte) error {
	gcm, err := bootstrapCipher(secretDir, true)
	if err != nil {
		return err
	}
	format := []byte(bootstrapFormat)
	sealed := gcm.Seal(append([]byte(nil), format...), nil, password, format)
	return writeAuthFile(dir, "bootstrap", sealed, false)
}

func migrateBootstrap(dir, secretDir string, b *accountBook) error {
	raw, err := readAuthFile(dir, "bootstrap")
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	if bytes.HasPrefix(raw, []byte(bootstrapFormat)) {
		return nil
	}
	if !b.matches(string(raw)) {
		return removeBootstrap(dir)
	}
	return saveBootstrap(dir, secretDir, raw)
}

func bootstrapPassword(dir, secretDir string) (string, error) {
	unavailable := errors.New("bootstrap password unavailable. Set a new WEB_PASSWORD in .env to recover access")
	lock, err := lockAccounts(dir)
	if err != nil {
		return "", unavailable
	}
	defer lock.Close()
	b, err := loadAccounts(dir)
	if err != nil || b.BootstrapRetired {
		return "", unavailable
	}
	raw, err := readAuthFile(dir, "bootstrap")
	if err != nil {
		return "", unavailable
	}
	format := []byte(bootstrapFormat)
	password := raw
	encrypted := bytes.HasPrefix(raw, format)
	if encrypted {
		gcm, err := bootstrapCipher(secretDir, false)
		if err != nil {
			return "", unavailable
		}
		password, err = gcm.Open(nil, nil, raw[len(format):], format)
		if err != nil {
			return "", unavailable
		}
	}
	if !b.matches(string(password)) {
		return "", unavailable
	}
	if !encrypted {
		if err := saveBootstrap(dir, secretDir, password); err != nil {
			return "", err
		}
	}
	return string(password), nil
}
