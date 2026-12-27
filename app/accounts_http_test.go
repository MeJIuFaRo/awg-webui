package main

import (
	"bytes"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

const (
	accountHTTPOrigin         = "https://panel.example"
	accountHTTPLegacyPassword = "legacy admin passphrase"
)

type accountHTTPIdentity struct {
	ID       string `json:"id"`
	Username string `json:"username"`
	Role     string `json:"role"`
	Language string `json:"language,omitempty"`
}

type accountHTTPClient struct {
	handler http.Handler
	cookie  *http.Cookie
}

func seedLegacyHTTPAccount(t *testing.T, password string) string {
	t.Helper()
	authDir := t.TempDir()
	legacy := credential{Username: "admin", Salt: randomBytes(16)}
	legacy.Hash = passwordHash(password, legacy.Salt)
	body, err := json.Marshal(legacy)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(authDir, "admin.json"), body, 0600); err != nil {
		t.Fatal(err)
	}
	return authDir
}

func (c accountHTTPClient) request(t *testing.T, method, path string, body any) *http.Request {
	t.Helper()
	var reader io.Reader
	switch payload := body.(type) {
	case nil:
	case io.Reader:
		reader = payload
	default:
		raw, err := json.Marshal(payload)
		if err != nil {
			t.Fatal(err)
		}
		reader = bytes.NewReader(raw)
	}
	r := httptest.NewRequest(method, accountHTTPOrigin+path, reader)
	r.Header.Set("Origin", accountHTTPOrigin)
	r.Header.Set("X-AWG", "1")
	if body != nil {
		r.Header.Set("Content-Type", "application/json")
	}
	if c.cookie != nil {
		r.AddCookie(c.cookie)
	}
	return r
}

func (c accountHTTPClient) serve(r *http.Request) *httptest.ResponseRecorder {
	w := httptest.NewRecorder()
	c.handler.ServeHTTP(w, r)
	return w
}

func (c accountHTTPClient) call(t *testing.T, method, path string, body any, status int) *httptest.ResponseRecorder {
	t.Helper()
	r := c.request(t, method, path, body)
	w := c.serve(r)
	requireAccountHTTPStatus(t, r, w, status)
	return w
}

func (c accountHTTPClient) reject(t *testing.T, method, path string, body any) {
	t.Helper()
	w := c.serve(c.request(t, method, path, body))
	if w.Code < 400 || w.Code >= 500 {
		t.Fatalf("%s %s: got %d, want a 4xx response", method, path, w.Code)
	}
}

func requireAccountHTTPStatus(t *testing.T, r *http.Request, w *httptest.ResponseRecorder, status int) {
	t.Helper()
	if w.Code != status {
		t.Fatalf("%s %s: got %d, want %d", r.Method, r.URL.Path, w.Code, status)
	}
}

func decodeAccountHTTPResponse(t *testing.T, w *httptest.ResponseRecorder, value any) {
	t.Helper()
	d := json.NewDecoder(w.Body)
	d.DisallowUnknownFields()
	if err := d.Decode(value); err != nil {
		t.Fatal(err)
	}
	if err := d.Decode(&struct{}{}); err != io.EOF {
		t.Fatal("unexpected data after the JSON response")
	}
}

func accountHTTPResponseCookie(t *testing.T, w *httptest.ResponseRecorder) *http.Cookie {
	t.Helper()
	resp := w.Result()
	defer resp.Body.Close()
	for _, cookie := range resp.Cookies() {
		if cookie.Name == "__Host-awg" {
			return cookie
		}
	}
	t.Fatal("missing __Host-awg cookie")
	return nil
}

func (c accountHTTPClient) login(t *testing.T, username, password, role string) (accountHTTPClient, accountHTTPIdentity) {
	t.Helper()
	w := c.call(t, http.MethodPost, "/api/v1/login", map[string]string{"username": username, "password": password}, http.StatusOK)
	var got struct {
		accountHTTPIdentity
		OK bool `json:"ok"`
	}
	decodeAccountHTTPResponse(t, w, &got)
	if !got.OK || got.ID == "" || got.Username != username || got.Role != role {
		t.Fatalf("login identity = %+v, want %q (%s) with an ID", got, username, role)
	}
	c.cookie = accountHTTPResponseCookie(t, w)
	if c.cookie.Value == "" || c.cookie.Path != "/" || c.cookie.Domain != "" || !c.cookie.Secure || !c.cookie.HttpOnly {
		t.Fatal("invalid __Host-awg cookie attributes")
	}
	return c, got.accountHTTPIdentity
}

func (c accountHTTPClient) create(t *testing.T, username, password, role string) accountHTTPIdentity {
	t.Helper()
	w := c.call(t, http.MethodPost, "/api/v1/accounts", map[string]string{"username": username, "password": password, "role": role}, http.StatusCreated)
	var got accountHTTPIdentity
	decodeAccountHTTPResponse(t, w, &got)
	if got.ID == "" || got.Username != username || got.Role != role {
		t.Fatalf("created account = %+v, want %q (%s) with an ID", got, username, role)
	}
	return got
}

func (c accountHTTPClient) checkSession(t *testing.T, want accountHTTPIdentity) {
	t.Helper()
	w := c.call(t, http.MethodGet, "/api/v1/session", nil, http.StatusOK)
	var got accountHTTPIdentity
	decodeAccountHTTPResponse(t, w, &got)
	if got != want {
		t.Fatalf("session = %+v, want %+v", got, want)
	}
}

func (c accountHTTPClient) checkList(t *testing.T, want ...accountHTTPIdentity) {
	t.Helper()
	w := c.call(t, http.MethodGet, "/api/v1/accounts", nil, http.StatusOK)
	var got struct {
		Accounts []accountHTTPIdentity `json:"accounts"`
	}
	decodeAccountHTTPResponse(t, w, &got)
	remaining := make(map[string]accountHTTPIdentity, len(want))
	for _, account := range want {
		remaining[account.ID] = account
	}
	for _, account := range got.Accounts {
		if remaining[account.ID] != account {
			t.Fatalf("unexpected or duplicate account %+v in %v", account, got.Accounts)
		}
		delete(remaining, account.ID)
	}
	if len(remaining) != 0 || len(got.Accounts) != len(want) {
		t.Fatalf("accounts = %v, want %v", got.Accounts, want)
	}
}

func accountHTTPResetPath(account accountHTTPIdentity) string {
	return "/api/v1/accounts/" + url.PathEscape(account.ID) + "/password"
}

// Even if authorization regresses, the proxy fails while reading the body,
// before making a request to an agent or DNS socket.
type unreadableAccountProxyBody struct{}

func (unreadableAccountProxyBody) Read([]byte) (int, error) { return 0, io.ErrUnexpectedEOF }

func TestLoginTipsPerAdministrator(t *testing.T) {
	const path = "/api/v1/login-tips"
	const password = accountHTTPLegacyPassword
	dir := seedLegacyHTTPAccount(t, password)
	server := newWebServer(dir)
	guest := accountHTTPClient{handler: server.handler()}
	admin, owner := guest.login(t, "admin", password, administrator)
	second := admin.create(t, "second", password, administrator)
	reader := admin.create(t, "reader", password, moderator)
	mod, _ := guest.login(t, reader.Username, password, moderator)
	other, _ := guest.login(t, second.Username, password, administrator)
	hide := object{"hidden": true}
	for _, tc := range []struct {
		name   string
		client accountHTTPClient
		id     string
		body   any
		status int
	}{
		{"anonymous", guest, owner.ID, hide, 401},
		{"moderator", mod, reader.ID, hide, 403},
		{"missing account", admin, "", hide, 409},
		{"account switched in another tab", other, owner.ID, hide, 409},
		{"missing hidden", admin, owner.ID, object{}, 400},
		{"null hidden", admin, owner.ID, object{"hidden": nil}, 400},
		{"non-boolean hidden", admin, owner.ID, object{"hidden": "true"}, 400},
		{"foreign ID in body", admin, owner.ID, object{"hidden": true, "id": second.ID}, 400},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := tc.client.request(t, http.MethodPut, path, tc.body)
			if tc.id != "" {
				r.Header.Set("X-AWG-Account", tc.id)
			}
			requireAccountHTTPStatus(t, r, tc.client.serve(r), tc.status)
		})
	}
	setHidden := func(client accountHTTPClient, id string, hidden bool) {
		t.Helper()
		r := client.request(t, http.MethodPut, path, object{"hidden": hidden})
		r.Header.Set("X-AWG-Account", id)
		w := client.serve(r)
		requireAccountHTTPStatus(t, r, w, http.StatusOK)
		var got struct {
			Hidden *bool `json:"hidden"`
		}
		decodeAccountHTTPResponse(t, w, &got)
		if got.Hidden == nil || *got.Hidden != hidden {
			t.Fatalf("expected hidden=%t", hidden)
		}
	}
	checkHiddenLogin := func(client accountHTTPClient, want accountHTTPIdentity) {
		t.Helper()
		w := client.call(t, "POST", "/api/v1/login", object{"username": want.Username, "password": password}, 200)
		var got struct {
			accountHTTPIdentity
			OK              bool `json:"ok"`
			LoginTipsHidden bool `json:"loginTipsHidden"`
		}
		decodeAccountHTTPResponse(t, w, &got)
		if !got.OK || got.accountHTTPIdentity != want || !got.LoginTipsHidden {
			t.Fatalf("expected hidden tips for %s, got %+v", want.ID, got)
		}
	}
	setHidden(admin, owner.ID, true)
	admin.checkSession(t, owner)
	admin.checkList(t, owner, second, reader)
	checkHiddenLogin(guest, owner)
	guest.login(t, second.Username, password, administrator)
	setHidden(other, second.ID, true)
	setHidden(admin, owner.ID, false)
	guest.login(t, owner.Username, password, administrator)

	// A portable account archive must neither contain nor reset local preferences.
	raw, err := exportAccounts(dir)
	if err != nil {
		t.Fatal(err)
	}
	book, err := parseAccountBackup(raw)
	if err != nil {
		t.Fatal(err)
	}
	if err := server.replaceAccounts(book, false); err != nil {
		t.Fatal(err)
	}
	restarted := accountHTTPClient{handler: newWebServer(dir).handler()}
	checkHiddenLogin(restarted, second)
	restarted.login(t, owner.Username, password, administrator)
}

func TestLoginTipsRejectSessionRevokedDuringWrite(t *testing.T) {
	guest := accountHTTPClient{handler: newWebServer(seedLegacyHTTPAccount(t, accountHTTPLegacyPassword)).handler()}
	admin, owner := guest.login(t, "admin", accountHTTPLegacyPassword, administrator)
	body := io.MultiReader(strings.NewReader(`{"hidden":true}`), onUpdateRead(func() {
		admin.call(t, "POST", "/api/v1/logout", nil, http.StatusOK)
	}))
	r := admin.request(t, "PUT", "/api/v1/login-tips", body)
	r.Header.Set("X-AWG-Account", owner.ID)
	requireAccountHTTPStatus(t, r, admin.serve(r), http.StatusUnauthorized)
	guest.login(t, owner.Username, accountHTTPLegacyPassword, administrator)
}

func TestAccountsHTTPFlow(t *testing.T) {
	authDir := seedLegacyHTTPAccount(t, accountHTTPLegacyPassword)
	anonymous := accountHTTPClient{handler: newWebServer(authDir).handler()}
	anonymous.call(t, http.MethodGet, "/api/v1/session", nil, http.StatusUnauthorized)
	anonymous.call(t, http.MethodGet, "/api/v1/accounts", nil, http.StatusUnauthorized)
	legacy, admin := anonymous.login(t, "admin", accountHTTPLegacyPassword, "administrator")
	legacy.checkSession(t, admin)
	legacy.checkList(t, admin)

	operatorName := "ops.1-_" + strings.Repeat("ж", 57)
	operatorPassword := strings.Repeat("Ж", 8)
	operator := legacy.create(t, operatorName, operatorPassword, "administrator")
	secondAdmin, loggedInOperator := anonymous.login(t, operatorName, operatorPassword, "administrator")
	if operator != loggedInOperator {
		t.Fatalf("login identity = %+v, want created account %+v", loggedInOperator, operator)
	}
	moderatorPassword := strings.Repeat("界", 256)
	moderator := secondAdmin.create(t, "м", moderatorPassword, "moderator")
	secondAdmin.reject(t, http.MethodPost, "/api/v1/accounts", map[string]string{
		"username": "М", "role": "moderator", "password": moderatorPassword,
	})
	secondAdmin.checkList(t, admin, operator, moderator)
	mod, loggedInModerator := anonymous.login(t, moderator.Username, moderatorPassword, moderator.Role)
	if moderator != loggedInModerator {
		t.Fatalf("login identity = %+v, want created account %+v", loggedInModerator, moderator)
	}
	mod.checkSession(t, moderator)

	t.Run("moderator permissions", func(t *testing.T) {
		for _, route := range []struct{ method, path string }{
			{http.MethodGet, "/api/v1/dns"},
			{http.MethodPatch, "/api/v1/dns"},
			{http.MethodPost, "/api/v1/dns/lists"},
			{http.MethodPatch, "/api/v1/dns/lists/example"},
			{http.MethodDelete, "/api/v1/dns/lists/example"},
			{http.MethodPost, "/api/v1/dns/refresh"},
			{http.MethodPut, "/api/v1/dns/order"},
			{http.MethodPut, "/api/v1/dns/rules"},
			{http.MethodPost, "/api/v1/dns/rules/import"},
			{http.MethodPost, "/api/v1/dns/check"},
			{http.MethodPost, "/api/v1/dns/cache/clear"},
			{http.MethodPost, "/api/v1/dns/stats/reset"},
			{http.MethodPost, "/api/v1/restart"},
			{http.MethodPut, "/api/v1/warp"},
		} {
			t.Run(route.method+" "+route.path, func(t *testing.T) {
				mod.call(t, route.method, route.path, unreadableAccountProxyBody{}, http.StatusForbidden)
			})
		}
		mod.call(t, http.MethodGet, "/api/v1/accounts", nil, http.StatusForbidden)
		mod.call(t, http.MethodPost, "/api/v1/accounts", map[string]string{
			"username": "other", "role": "administrator", "password": accountHTTPLegacyPassword,
		}, http.StatusForbidden)
		mod.call(t, http.MethodPut, accountHTTPResetPath(admin), map[string]string{"password": moderatorPassword}, http.StatusForbidden)
		mod.call(t, http.MethodGet, "/api/v1/speed/ping", nil, http.StatusNoContent)
		w := mod.call(t, http.MethodGet, "/api/v1/speed/download?bytes=32", nil, http.StatusOK)
		if w.Body.Len() != 32 {
			t.Fatalf("download length = %d, want 32", w.Body.Len())
		}
		r := mod.request(t, http.MethodPost, "/api/v1/speed/upload", strings.NewReader("sample"))
		r.Header.Set("Content-Type", "application/octet-stream")
		requireAccountHTTPStatus(t, r, mod.serve(r), http.StatusNoContent)
	})

	otherModSession, _ := anonymous.login(t, moderator.Username, moderatorPassword, moderator.Role)
	logout := mod.call(t, http.MethodPost, "/api/v1/logout", nil, http.StatusOK)
	if cookie := accountHTTPResponseCookie(t, logout); cookie.Value != "" || cookie.MaxAge >= 0 {
		t.Fatal("logout did not remove the session cookie")
	}
	mod.call(t, http.MethodGet, "/api/v1/session", nil, http.StatusUnauthorized)
	otherModSession.checkSession(t, moderator)
	mod, _ = anonymous.login(t, moderator.Username, moderatorPassword, moderator.Role)
	mod.checkSession(t, moderator)

	otherAdminSession, _ := anonymous.login(t, admin.Username, accountHTTPLegacyPassword, admin.Role)
	resetPassword := strings.Repeat("界", 8)
	secondAdmin.reject(t, http.MethodPut, accountHTTPResetPath(admin), map[string]string{"password": strings.Repeat("Ж", 7)})
	otherAdminSession.checkSession(t, admin)
	secondAdmin.call(t, http.MethodPut, accountHTTPResetPath(admin), map[string]string{"password": resetPassword}, http.StatusOK)
	legacy.call(t, http.MethodGet, "/api/v1/session", nil, http.StatusUnauthorized)
	otherAdminSession.call(t, http.MethodGet, "/api/v1/session", nil, http.StatusUnauthorized)
	secondAdmin.checkSession(t, operator)
	mod.checkSession(t, moderator)
	anonymous.call(t, http.MethodPost, "/api/v1/login", map[string]string{
		"username": admin.Username, "password": accountHTTPLegacyPassword,
	}, http.StatusUnauthorized)
	legacy, _ = anonymous.login(t, admin.Username, resetPassword, admin.Role)
	legacy.checkSession(t, admin)

	newModeratorPassword := strings.Repeat("Н", 8)
	mod.reject(t, http.MethodPut, "/api/v1/password", map[string]string{
		"currentPassword": moderatorPassword, "password": strings.Repeat("Н", 7),
	})
	mod.checkSession(t, moderator)
	mod.call(t, http.MethodPut, "/api/v1/password", map[string]string{
		"currentPassword": moderatorPassword, "password": newModeratorPassword,
	}, http.StatusOK)
	mod.call(t, http.MethodGet, "/api/v1/session", nil, http.StatusUnauthorized)
	otherModSession.call(t, http.MethodGet, "/api/v1/session", nil, http.StatusUnauthorized)
	legacy.checkSession(t, admin)
	secondAdmin.checkSession(t, operator)

	restarted := accountHTTPClient{handler: newWebServer(authDir).handler()}
	legacyAfterRestart, _ := restarted.login(t, admin.Username, resetPassword, admin.Role)
	legacyAfterRestart.checkSession(t, admin)
	legacyAfterRestart.checkList(t, admin, operator, moderator)
	modAfterRestart, _ := restarted.login(t, moderator.Username, newModeratorPassword, moderator.Role)
	modAfterRestart.checkSession(t, moderator)
	operatorAfterRestart, _ := restarted.login(t, operator.Username, operatorPassword, operator.Role)
	operatorAfterRestart.checkSession(t, operator)
}

func TestAccountsHTTPValidation(t *testing.T) {
	anonymous := accountHTTPClient{handler: newWebServer(seedLegacyHTTPAccount(t, accountHTTPLegacyPassword)).handler()}
	admin, adminAccount := anonymous.login(t, "admin", accountHTTPLegacyPassword, "administrator")
	for _, tc := range []struct{ name, username, role, password string }{
		{"empty username", "", "moderator", accountHTTPLegacyPassword},
		{"long username", strings.Repeat("a", 65), "moderator", accountHTTPLegacyPassword},
		{"invalid username characters", "bad/name", "moderator", accountHTTPLegacyPassword},
		{"duplicate username", "admin", "moderator", accountHTTPLegacyPassword},
		{"case-insensitive duplicate", "ADMIN", "moderator", accountHTTPLegacyPassword},
		{"missing role", "new-user", "", accountHTTPLegacyPassword},
		{"unknown role", "new-user", "owner", accountHTTPLegacyPassword},
		{"short password in runes", "new-user", "moderator", strings.Repeat("Ж", 7)},
		{"long password in runes", "new-user", "moderator", strings.Repeat("界", 257)},
		{"newline in password", "new-user", "moderator", "sample account\npassphrase"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			body := map[string]string{"username": tc.username, "password": tc.password}
			if tc.role != "" {
				body["role"] = tc.role
			}
			admin.reject(t, http.MethodPost, "/api/v1/accounts", body)
		})
	}
	for _, tc := range []struct{ name, method, path, body string }{
		{"unexpected field", http.MethodPost, "/api/v1/accounts", `{"username":"new-user","role":"moderator","password":"sample account passphrase","id":"provided-id"}`},
		{"malformed JSON", http.MethodPost, "/api/v1/accounts", `{"username":`},
		{"self reset", http.MethodPut, accountHTTPResetPath(adminAccount), `{"password":"sample account passphrase"}`},
		{"wrong current password", http.MethodPut, "/api/v1/password", `{"currentPassword":"wrong current password","password":"sample account passphrase"}`},
		{"missing current password", http.MethodPut, "/api/v1/password", `{"password":"sample account passphrase"}`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			admin.reject(t, tc.method, tc.path, strings.NewReader(tc.body))
		})
	}
	for _, tc := range []struct {
		name, method, path, header, value string
		body                              any
	}{
		{"login without X-AWG", http.MethodPost, "/api/v1/login", "X-AWG", "",
			map[string]string{"username": adminAccount.Username, "password": accountHTTPLegacyPassword}},
		{"cross-site account creation", http.MethodPost, "/api/v1/accounts", "Sec-Fetch-Site", "cross-site",
			map[string]string{"username": "csrf-user", "role": "administrator", "password": accountHTTPLegacyPassword}},
		{"password change from another origin", http.MethodPut, "/api/v1/password", "Origin", "https://other.example",
			map[string]string{"currentPassword": accountHTTPLegacyPassword, "password": "sample account passphrase"}},
		{"logout without X-AWG", http.MethodPost, "/api/v1/logout", "X-AWG", "", nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			client := admin
			if tc.path == "/api/v1/login" {
				client = anonymous
			}
			r := client.request(t, tc.method, tc.path, tc.body)
			if tc.value == "" {
				r.Header.Del(tc.header)
			} else {
				r.Header.Set(tc.header, tc.value)
			}
			requireAccountHTTPStatus(t, r, client.serve(r), http.StatusForbidden)
		})
	}
	admin.checkSession(t, adminAccount)
	admin.checkList(t, adminAccount)
}
