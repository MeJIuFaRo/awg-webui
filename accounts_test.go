package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestAccountInitAndRecovery(t *testing.T) {
	const configured = "first installation passphrase"
	const changed = "different passphrase after change"
	const recovery = "reset from environment"
	dir := t.TempDir()
	init := func(name, pw string) {
		t.Helper()
		if err := initializeAccounts(dir, name, pw); err != nil {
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
	if err := initializeAccounts(dir, "помощник", recovery); err == nil {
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

func TestEnvironmentPasswordRetiresBootstrap(t *testing.T) {
	dir := t.TempDir()
	if err := initializeAccounts(dir, "admin", ""); err != nil {
		t.Fatal(err)
	}
	initial, err := bootstrapPassword(dir)
	if err != nil {
		t.Fatal(err)
	}
	if err := initializeAccounts(dir, "admin", "short"); err == nil {
		t.Fatal("accepted invalid replacement")
	}
	if got, err := bootstrapPassword(dir); err != nil || got != initial {
		t.Fatal("lost the original login on a failed change")
	}
	const replacement = "updated primary passphrase"
	if err := initializeAccounts(dir, "admin", replacement); err != nil {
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
	if err := initializeAccounts(dir, "admin", ""); err != nil {
		t.Fatal(err)
	}
	pw, err := bootstrapPassword(dir)
	if err != nil {
		t.Fatal(err)
	}
	anon := accountHTTPClient{handler: newWebServer(dir).handler()}
	admin, _ := anon.login(t, "admin", pw, administrator)
	admin.call(t, "PUT", "/api/v1/password", object{"currentPassword": pw, "password": "primary user passphrase"}, 200)
	if _, err := os.Stat(filepath.Join(dir, "bootstrap")); !os.IsNotExist(err) {
		t.Fatal("bootstrap retained after password change")
	}
	if _, err := bootstrapPassword(dir); err == nil {
		t.Fatal("stale password returned")
	}
}

func TestSuccessfulLoginDoesNotResetOtherFailures(t *testing.T) {
	dir := seedLegacyHTTPAccount(t)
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
