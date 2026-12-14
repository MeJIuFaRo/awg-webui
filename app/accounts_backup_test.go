package main

import (
	"bytes"
	"encoding/json"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func backupTestVerifier(username string) credential {
	return credential{Username: username, Salt: bytes.Repeat([]byte{1}, 16), Hash: bytes.Repeat([]byte{2}, 32)}
}

func TestAccountBackupStrictValidation(t *testing.T) {
	fixture := accountsBackup{
		Primary: accountBackupEntry(account{primaryID, administrator, backupTestVerifier("owner")}),
		Accounts: []accountBackupRecord{
			accountBackupEntry(account{strings.Repeat("a", 32), administrator, backupTestVerifier("kiosk")}),
			accountBackupEntry(account{strings.Repeat("b", 32), moderator, backupTestVerifier("operator")}),
		},
	}
	encode := func(value accountsBackup) string {
		t.Helper()
		raw, err := json.Marshal(value)
		if err != nil {
			t.Fatal(err)
		}
		return string(raw)
	}
	valid := encode(fixture)
	if got, err := parseAccountBackup([]byte(valid)); err != nil || got.Username != "owner" || len(got.Accounts) != 2 {
		t.Fatal("valid account archive rejected", err)
	}
	for _, tc := range []struct {
		name string
		edit func(*accountsBackup)
	}{
		{"primary role", func(b *accountsBackup) { b.Primary.Role = moderator }},
		{"primary ID", func(b *accountsBackup) { b.Primary.ID = "another" }},
		{"primary name", func(b *accountsBackup) { b.Primary.Username = " " }},
		{"invalid ID", func(b *accountsBackup) { b.Accounts[0].ID = strings.Repeat("/", 32) }},
		{"reserved ID", func(b *accountsBackup) { b.Accounts[0].ID = primaryID }},
		{"duplicate ID", func(b *accountsBackup) { b.Accounts[0].ID = b.Accounts[1].ID }},
		{"unsupported role", func(b *accountsBackup) { b.Accounts[0].Role = "owner" }},
		{"invalid name", func(b *accountsBackup) { b.Accounts[0].Username = "invalid/login" }},
		{"primary name collision", func(b *accountsBackup) { b.Accounts[0].Username = "OWNER" }},
		{"Unicode name collision", func(b *accountsBackup) { b.Accounts[1].Username = "KIOSK" }},
		{"short salt", func(b *accountsBackup) { b.Accounts[0].Salt = "AQ==" }},
		{"short hash", func(b *accountsBackup) { b.Primary.Hash = "AQ==" }},
		{"invalid base64", func(b *accountsBackup) { b.Primary.Hash = "?" }},
		{"null account list", func(b *accountsBackup) { b.Accounts = nil }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			value := fixture
			value.Accounts = append([]accountBackupRecord(nil), fixture.Accounts...)
			tc.edit(&value)
			if _, err := parseAccountBackup([]byte(encode(value))); err == nil {
				t.Fatal("malformed account archive accepted")
			}
		})
	}
	for _, tc := range []struct{ name, raw string }{
		{"configured verifier", `{"Configured":null,` + valid[1:]},
		{"nested configured verifier", strings.Replace(valid, `"primary":{`, `"primary":{"configured":null,`, 1)},
		{"foreign field", strings.Replace(valid, `"id":"admin"`, `"id":"admin","bootstrap":null`, 1)},
		{"duplicate field", strings.Replace(valid, `"id":"admin"`, `"id":"admin","id":"admin"`, 1)},
		{"missing field", strings.Replace(valid, `"username":"owner",`, "", 1)},
		{"mis-cased field", strings.Replace(valid, `"username":"owner"`, `"Username":"owner"`, 1)},
		{"second JSON document", valid + ` {}`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if _, err := parseAccountBackup([]byte(tc.raw)); err == nil {
				t.Fatal("unexpected fields or extra data accepted")
			}
		})
	}
}

func TestRestoreAccountBackupKeepsLocalEnvironment(t *testing.T) {
	const localName, localPassword = "local-owner", "current env password"
	const archivedName, archivedPassword = "archived-owner", "archived password"
	const secondaryPassword = "secondary password"
	const changedPassword = "changed env password"
	dir, secretDir := t.TempDir(), t.TempDir()
	init := func(name, password string) {
		t.Helper()
		if err := initializeAccounts(dir, secretDir, name, password); err != nil {
			t.Fatal(err)
		}
	}
	init(localName, localPassword)
	source := &accountBook{
		credential:         newCredential(archivedName, archivedPassword),
		Accounts:           []account{{token(), moderator, newCredential(localName, secondaryPassword)}},
		Configured:         &credential{Username: "source-environment", Salt: bytes.Repeat([]byte{3}, 16), Hash: bytes.Repeat([]byte{4}, 32)},
		ConfiguredUsername: "source-environment",
		BootstrapRetired:   true,
	}
	archiveDir := t.TempDir()
	if err := source.save(archiveDir); err != nil {
		t.Fatal(err)
	}
	raw, err := exportAccounts(archiveDir)
	if err != nil {
		t.Fatal(err)
	}
	if bytes.Contains(raw, []byte("source-environment")) || bytes.Contains(raw, []byte(archivedPassword)) || bytes.Contains(raw, []byte(secondaryPassword)) {
		t.Fatal("local configuration or plaintext password included in archive")
	}
	book, err := parseAccountBackup(raw)
	if err != nil {
		t.Fatal(err)
	}
	s := newWebServer(dir)
	anonymous := accountHTTPClient{handler: s.handler()}
	oldSession, _ := anonymous.login(t, localName, localPassword, administrator)
	if err := s.replaceAccounts(book, false); err != nil {
		t.Fatal(err)
	}
	oldSession.call(t, http.MethodGet, "/api/v1/session", nil, http.StatusUnauthorized)
	init(localName, localPassword)
	admin, primary := anonymous.login(t, archivedName, archivedPassword, administrator)
	_, secondary := anonymous.login(t, localName, secondaryPassword, moderator)
	admin.checkList(t, primary, secondary)

	init(localName, changedPassword)
	admin, _ = anonymous.login(t, archivedName, changedPassword, administrator)
	admin.checkList(t, primary, secondary)
	init("renamed-owner", changedPassword)
	admin, renamed := anonymous.login(t, "renamed-owner", changedPassword, administrator)
	admin.checkList(t, renamed, secondary)
}

func TestRestoreAccountBackupRetiresBootstrapAndIdenticalSessions(t *testing.T) {
	dir, secretDir := t.TempDir(), t.TempDir()
	if err := initializeAccounts(dir, secretDir, "admin", ""); err != nil {
		t.Fatal(err)
	}
	password, err := bootstrapPassword(dir, secretDir)
	if err != nil {
		t.Fatal(err)
	}
	s := newWebServer(dir)
	anonymous := accountHTTPClient{handler: s.handler()}
	admin, identity := anonymous.login(t, "admin", password, administrator)
	raw, err := exportAccounts(dir)
	if err != nil {
		t.Fatal(err)
	}
	book, err := parseAccountBackup(raw)
	if err != nil {
		t.Fatal(err)
	}
	book.Configured = &book.credential
	if err := s.replaceAccounts(book, false); err == nil {
		t.Fatal("replacement accepted injected local configuration")
	}
	admin.checkSession(t, identity)
	if _, err := os.Stat(filepath.Join(dir, "bootstrap")); err != nil {
		t.Fatal("rejected replacement removed bootstrap")
	}
	book.Configured = nil
	if err := s.replaceAccounts(book, false); err != nil {
		t.Fatal(err)
	}
	admin.call(t, http.MethodGet, "/api/v1/session", nil, http.StatusUnauthorized)
	if _, err := os.Stat(filepath.Join(dir, "bootstrap")); !os.IsNotExist(err) {
		t.Fatal("restore did not delete bootstrap")
	}
	if _, err := bootstrapPassword(dir, secretDir); err == nil {
		t.Fatal("restore did not retire bootstrap access")
	}
	admin, _ = anonymous.login(t, "admin", password, administrator)
	admin.checkSession(t, identity)
}

func TestRestoreAccountBackupWriteFailureKeepsPreviousState(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("requires an unprivileged user to enforce directory permissions")
	}
	dir := t.TempDir()
	const password = "original admin password"
	previous := &accountBook{credential: newCredential("admin", password)}
	if err := previous.save(dir); err != nil {
		t.Fatal(err)
	}
	bootstrap := filepath.Join(dir, "bootstrap")
	if err := os.WriteFile(bootstrap, []byte(password), 0600); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(dir, "admin.json")
	before, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	s := newWebServer(dir)
	anonymous := accountHTTPClient{handler: s.handler()}
	admin, identity := anonymous.login(t, "admin", password, administrator)
	if err := os.Chmod(dir, 0500); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := os.Chmod(dir, 0700); err != nil {
			t.Error(err)
		}
	})
	if err := s.replaceAccounts(&accountBook{credential: backupTestVerifier("new-admin")}, false); err == nil {
		t.Fatal("restore succeeded in an unwritable directory")
	}
	after, err := os.ReadFile(path)
	if err != nil || !bytes.Equal(after, before) {
		t.Fatal("failed restore changed the account file")
	}
	if got, err := os.ReadFile(bootstrap); err != nil || string(got) != password {
		t.Fatal("failed restore changed bootstrap")
	}
	admin.checkSession(t, identity)
}
