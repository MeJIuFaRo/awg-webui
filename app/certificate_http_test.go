package main

import (
	"io"
	"net/http"
	"strings"
	"testing"
)

func TestCertificateRequiresLiveAdministrator(t *testing.T) {
	s := newWebServer(seedLegacyHTTPAccount(t, accountHTTPLegacyPassword))
	var calls int
	s.certClient.Transport = updateTransport(func(r *http.Request) (*http.Response, error) {
		calls++
		if r.URL.Path != "/certificate" || r.Header.Get("Cookie") != "" || r.Header.Get("Authorization") != "" {
			t.Fatal("invalid TLS control request")
		}
		raw, _ := io.ReadAll(r.Body)
		if r.Method == "PUT" && !strings.Contains(string(raw), "test-key") {
			t.Fatal("missing certificate request")
		}
		return &http.Response{StatusCode: 202, Body: io.NopCloser(strings.NewReader(`{"mode":"manual","pending":true,"privateKey":"test-key"}`))}, nil
	})
	guest := accountHTTPClient{handler: s.handler()}
	admin, _ := guest.login(t, "admin", accountHTTPLegacyPassword, administrator)
	admin.create(t, "operator", "moderator-password", moderator)
	reader, _ := guest.login(t, "operator", "moderator-password", moderator)
	payload := object{"certificate": "chain", "privateKey": "test-key"}
	for _, method := range []string{"GET", "PUT", "DELETE"} {
		guest.call(t, method, certificateRoute, payload, 401)
		reader.call(t, method, certificateRoute, payload, 403)
	}
	forged := admin.request(t, "PUT", certificateRoute, payload)
	forged.Header.Del("X-AWG")
	if admin.serve(forged).Code != 403 {
		t.Fatal("missing CSRF check")
	}
	admin.call(t, "PUT", certificateRoute, strings.NewReader(strings.Repeat("x", 256<<10+1)), 413)
	if calls != 0 {
		t.Fatal("invalid request reached the supervisor")
	}
	for _, method := range []string{"GET", "PUT", "DELETE"} {
		w := admin.call(t, method, certificateRoute, payload, 202)
		if strings.Contains(w.Body.String(), "test-key") || w.Header().Get("Cache-Control") != "no-store" {
			t.Fatal("unsafe TLS response")
		}
	}
	if calls != 3 {
		t.Fatal("missing supervisor request")
	}
}
