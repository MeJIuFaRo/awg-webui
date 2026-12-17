package main

import (
	"fmt"
	"net/http"
	"strings"
	"testing"
)

const accountLanguagePath = "/api/v1/language"

func setAccountLanguage(t *testing.T, client accountHTTPClient, language string) {
	t.Helper()
	w := client.call(t, http.MethodPut, accountLanguagePath, map[string]string{"language": language}, http.StatusOK)
	var got struct {
		Language *string `json:"language"`
	}
	decodeAccountHTTPResponse(t, w, &got)
	if got.Language == nil {
		t.Fatalf("language response must contain the string %q", language)
	}
	if *got.Language != language {
		t.Fatalf("language response = %q, want %q", *got.Language, language)
	}
}

func loginWithAccountLanguage(t *testing.T, anonymous accountHTTPClient, want accountHTTPIdentity, password string) accountHTTPClient {
	t.Helper()
	client, got := anonymous.login(t, want.Username, password, want.Role)
	if got != want {
		t.Fatalf("login identity = %+v, want %+v", got, want)
	}
	return client
}

type accountIdentityWithoutLanguage struct {
	ID       string `json:"id"`
	Username string `json:"username"`
	Role     string `json:"role"`
}

func checkAccountSessionWithoutLanguage(t *testing.T, client accountHTTPClient, want accountHTTPIdentity) {
	t.Helper()
	w := client.call(t, http.MethodGet, "/api/v1/session", nil, http.StatusOK)
	var got accountIdentityWithoutLanguage
	decodeAccountHTTPResponse(t, w, &got)
	if got.ID != want.ID || got.Username != want.Username || got.Role != want.Role {
		t.Fatalf("session = %+v, want %+v", got, want)
	}
}

func TestAccountLanguageHTTPFlow(t *testing.T) {
	authDir := seedLegacyHTTPAccount(t, accountHTTPLegacyPassword)
	anonymous := accountHTTPClient{handler: newWebServer(authDir).handler()}
	anonymous.call(t, http.MethodPut, accountLanguagePath, map[string]string{"language": "RU"}, http.StatusUnauthorized)
	admin, adminAccount := anonymous.login(t, "admin", accountHTTPLegacyPassword, "administrator")
	checkAccountSessionWithoutLanguage(t, admin, adminAccount)

	const moderatorPassword = "moderator passphrase"
	moderatorAccount := admin.create(t, "moderator", moderatorPassword, "moderator")
	moderator := loginWithAccountLanguage(t, anonymous, moderatorAccount, moderatorPassword)
	otherModeratorSession := loginWithAccountLanguage(t, anonymous, moderatorAccount, moderatorPassword)

	setAccountLanguage(t, admin, "RU")
	adminAccount.Language = "RU"
	admin.checkSession(t, adminAccount)
	checkAccountSessionWithoutLanguage(t, moderator, moderatorAccount)

	setAccountLanguage(t, moderator, "EN")
	moderatorAccount.Language = "EN"
	moderator.checkSession(t, moderatorAccount)
	otherModeratorSession.checkSession(t, moderatorAccount)
	admin.checkSession(t, adminAccount)

	w := admin.call(t, http.MethodGet, "/api/v1/accounts", nil, http.StatusOK)
	var list struct {
		Accounts []accountIdentityWithoutLanguage `json:"accounts"`
	}
	decodeAccountHTTPResponse(t, w, &list)
	if len(list.Accounts) != 2 {
		t.Fatalf("accounts = %+v, want both accounts without language", list.Accounts)
	}

	t.Run("invalid requests leave account languages unchanged", func(t *testing.T) {
		for _, tc := range []struct{ name, body string }{
			{"unknown field", `{"language":"RU","extra":true}`},
			{"foreign account ID", fmt.Sprintf(`{"language":"EN","id":%q}`, adminAccount.ID)},
			{"unsupported language", `{"language":"DE"}`},
			{"lowercase language", `{"language":"ru"}`},
			{"non-string language", `{"language":42}`},
			{"null language", `{"language":null}`},
			{"null payload", `null`},
			{"missing language", `{}`},
		} {
			t.Run(tc.name, func(t *testing.T) {
				moderator.call(t, http.MethodPut, accountLanguagePath, strings.NewReader(tc.body), http.StatusBadRequest)
			})
		}
		t.Run("stale account header", func(t *testing.T) {
			r := moderator.request(t, http.MethodPut, accountLanguagePath, map[string]string{"language": ""})
			r.Header.Set("X-AWG-Account", adminAccount.ID)
			requireAccountHTTPStatus(t, r, moderator.serve(r), http.StatusConflict)
		})
		moderator.checkSession(t, moderatorAccount)
		admin.checkSession(t, adminAccount)
	})

	moderator.call(t, http.MethodPost, "/api/v1/logout", nil, http.StatusOK)
	moderator.call(t, http.MethodGet, "/api/v1/session", nil, http.StatusUnauthorized)
	otherModeratorSession.checkSession(t, moderatorAccount)
	loginWithAccountLanguage(t, anonymous, moderatorAccount, moderatorPassword)

	restarted := accountHTTPClient{handler: newWebServer(authDir).handler()}
	admin = loginWithAccountLanguage(t, restarted, adminAccount, accountHTTPLegacyPassword)
	admin.checkSession(t, adminAccount)
	moderator = loginWithAccountLanguage(t, restarted, moderatorAccount, moderatorPassword)
	moderator.checkSession(t, moderatorAccount)

	setAccountLanguage(t, moderator, "")
	moderatorAccount.Language = ""
	checkAccountSessionWithoutLanguage(t, moderator, moderatorAccount)
	admin.checkSession(t, adminAccount)

	restarted = accountHTTPClient{handler: newWebServer(authDir).handler()}
	moderator = loginWithAccountLanguage(t, restarted, moderatorAccount, moderatorPassword)
	checkAccountSessionWithoutLanguage(t, moderator, moderatorAccount)
}
