package main

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestAccountInitAndRecovery(t *testing.T) {
	const configured = "initial8"
	const changed = "different passphrase after change"
	const recovery = "reset from environment"
	dir := t.TempDir()
	secretDir := t.TempDir()
	init := func(name, pw string) {
		t.Helper()
		if err := initializeAccounts(dir, secretDir, name, pw); err != nil {
			t.Fatal(err)
		}
	}
	clients := accountHTTPClient{handler: newWebServer(dir).handler()}
	init("owner", configured)
	admin, _ := clients.login(t, "owner", configured, administrator)
	peer := admin.create(t, "Помощник", "other account passphrase", moderator)
	other, _ := clients.login(t, peer.Username, "other account passphrase", moderator)
	admin.call(t, "PUT", "/api/v1/password", object{"currentPassword": configured, "password": changed}, 200)
	init("owner", configured)
	admin, _ = clients.login(t, "owner", changed, administrator)
	if err := initializeAccounts(dir, secretDir, "помощник", recovery); err == nil {
		t.Fatal("duplicate WEB_USERNAME accepted")
	}
	init("renamed", "")
	admin.call(t, "GET", "/api/v1/session", nil, 401)
	clients.login(t, "renamed", changed, administrator)
	init("renamed", recovery)
	clients.login(t, "renamed", recovery, administrator)
	other.checkSession(t, peer)
	info, err := os.Stat(filepath.Join(dir, "admin.json"))
	if err != nil || info.Mode().Perm() != 0600 {
		t.Fatal("account file permissions")
	}
	raw, err := os.ReadFile(filepath.Join(dir, "admin.json"))
	if err != nil {
		t.Fatal(err)
	}
	for _, pw := range []string{configured, changed, recovery, "other account passphrase"} {
		if strings.Contains(string(raw), pw) {
			t.Fatal("plain password in the account store")
		}
	}
}

func TestLegacyEnvironmentPasswordBelowMinimum(t *testing.T) {
	legacyPassword := strings.Repeat("Ж", 7)
	secretDir := t.TempDir()
	if err := initializeAccounts(t.TempDir(), secretDir, "admin", legacyPassword); err == nil {
		t.Fatal("accepted a new seven-rune WEB_PASSWORD")
	}

	dir := seedLegacyHTTPAccount(t, legacyPassword)
	anonymous := accountHTTPClient{handler: newWebServer(dir).handler()}
	admin, account := anonymous.login(t, "admin", legacyPassword, administrator)
	if err := initializeAccounts(dir, secretDir, "admin", legacyPassword); err != nil {
		t.Fatal(err)
	}
	admin.checkSession(t, account)

	const changed = "updated8"
	admin.call(t, "PUT", "/api/v1/password", object{"currentPassword": legacyPassword, "password": changed}, 200)
	if err := initializeAccounts(dir, secretDir, "admin", legacyPassword); err != nil {
		t.Fatal(err)
	}
	admin, _ = anonymous.login(t, "admin", changed, administrator)
	admin.checkSession(t, account)
	for _, path := range []string{filepath.Join(dir, "bootstrap"), filepath.Join(secretDir, bootstrapKeyName)} {
		if _, err := os.Stat(path); !os.IsNotExist(err) {
			t.Fatalf("existing account created %s: %v", filepath.Base(path), err)
		}
	}
}

func TestEnvironmentPasswordRetiresBootstrap(t *testing.T) {
	dir := t.TempDir()
	secretDir := t.TempDir()
	if err := initializeAccounts(dir, secretDir, "admin", ""); err != nil {
		t.Fatal(err)
	}
	initial, err := bootstrapPassword(dir, secretDir)
	if err != nil {
		t.Fatal(err)
	}
	checkEncryptedBootstrap(t, dir, secretDir, initial)
	if err := initializeAccounts(dir, secretDir, "admin", strings.Repeat("Ж", 7)); err == nil {
		t.Fatal("accepted invalid replacement")
	}
	if got, err := bootstrapPassword(dir, secretDir); err != nil || got != initial {
		t.Fatal("lost the original login on a failed change")
	}
	replacement := strings.Repeat("Ж", 8)
	if err := initializeAccounts(dir, secretDir, "admin", replacement); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(dir, "bootstrap")); !os.IsNotExist(err) {
		t.Fatal("bootstrap retained after password replacement")
	}
	client := accountHTTPClient{handler: newWebServer(dir).handler()}
	client.login(t, "admin", replacement, administrator)
}

func TestPrimaryPasswordRetiresBootstrap(t *testing.T) {
	dir := t.TempDir()
	secretDir := t.TempDir()
	if err := initializeAccounts(dir, secretDir, "admin", ""); err != nil {
		t.Fatal(err)
	}
	pw, err := bootstrapPassword(dir, secretDir)
	if err != nil {
		t.Fatal(err)
	}
	anon := accountHTTPClient{handler: newWebServer(dir).handler()}
	admin, _ := anon.login(t, "admin", pw, administrator)
	admin.call(t, "PUT", "/api/v1/password", object{"currentPassword": pw, "password": "primary user passphrase"}, 200)
	if _, err := os.Stat(filepath.Join(dir, "bootstrap")); !os.IsNotExist(err) {
		t.Fatal("bootstrap retained after password change")
	}
	if _, err := bootstrapPassword(dir, secretDir); err == nil {
		t.Fatal("stale password returned")
	}
}

func checkEncryptedBootstrap(t *testing.T, dir, secretDir, password string) []byte {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join(dir, "bootstrap"))
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.HasPrefix(raw, []byte(bootstrapFormat)) || bytes.Contains(raw, []byte(password)) {
		t.Fatal("bootstrap is not encrypted")
	}
	for _, path := range []string{filepath.Join(dir, "bootstrap"), filepath.Join(secretDir, bootstrapKeyName)} {
		info, err := os.Stat(path)
		if err != nil {
			t.Fatal(err)
		}
		if info.Mode().Perm() != 0600 {
			t.Fatalf("%s permissions = %o, want 0600", filepath.Base(path), info.Mode().Perm())
		}
	}
	key, err := os.ReadFile(filepath.Join(secretDir, bootstrapKeyName))
	if err != nil || len(key) != 32 {
		t.Fatal("missing separate AES-256 key")
	}
	return raw
}

func TestLegacyBootstrapMigration(t *testing.T) {
	for _, fromInit := range []bool{true, false} {
		name := "password command"
		if fromInit {
			name = "initialization"
		}
		t.Run(name, func(t *testing.T) {
			dir := seedLegacyHTTPAccount(t, accountHTTPLegacyPassword)
			secretDir := t.TempDir()
			path := filepath.Join(dir, "bootstrap")
			if err := os.WriteFile(path, []byte(accountHTTPLegacyPassword), 0600); err != nil {
				t.Fatal(err)
			}
			if fromInit {
				if err := initializeAccounts(dir, secretDir, "admin", ""); err != nil {
					t.Fatal(err)
				}
				checkEncryptedBootstrap(t, dir, secretDir, accountHTTPLegacyPassword)
			}
			if got, err := bootstrapPassword(dir, secretDir); err != nil || got != accountHTTPLegacyPassword {
				t.Fatal("valid legacy bootstrap unavailable after migration")
			}
			raw := checkEncryptedBootstrap(t, dir, secretDir, accountHTTPLegacyPassword)
			missingKey := t.TempDir()
			if _, err := bootstrapPassword(dir, missingKey); err == nil {
				t.Fatal("bootstrap available without its key")
			}
			if _, err := os.Stat(filepath.Join(missingKey, bootstrapKeyName)); !os.IsNotExist(err) {
				t.Fatal("reading created a replacement key")
			}
			raw[len(raw)-1] ^= 1
			if err := os.WriteFile(path, raw, 0600); err != nil {
				t.Fatal(err)
			}
			if _, err := bootstrapPassword(dir, secretDir); err == nil {
				t.Fatal("tampered bootstrap accepted")
			}
		})
	}
}

func TestSuccessfulLoginDoesNotResetOtherFailures(t *testing.T) {
	dir := seedLegacyHTTPAccount(t, accountHTTPLegacyPassword)
	anon := accountHTTPClient{handler: newWebServer(dir).handler()}
	attempt := func(status int) {
		anon.call(t, "POST", "/api/v1/login", object{"username": "unknown", "password": "login rejected"}, status)
	}
	attempt(401)
	anon.login(t, "admin", accountHTTPLegacyPassword, administrator)
	for range 5 {
		attempt(401)
	}
	attempt(429)
}

func TestModeratorRouteScope(t *testing.T) {
	for _, route := range []string{"GET /api/v1/status", "GET /api/v1/traffic", "GET /api/v1/warp", "POST /api/v1/clients", "PATCH /api/v1/clients/{id}", "DELETE /api/v1/clients/{id}", "POST /api/v1/clients/{id}/rotate", "POST /api/v1/clients/{id}/profile"} {
		if !moderatorRoute(route) {
			t.Errorf("moderator cannot use %s", route)
		}
	}
	for _, route := range []string{"GET /api/v1/clients/{id}/future", "GET /api/v1/other", "POST /api/v1/restart", "PUT /api/v1/warp"} {
		if moderatorRoute(route) {
			t.Errorf("unexpected grant for %s", route)
		}
	}
}
