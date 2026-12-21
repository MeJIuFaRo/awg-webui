package main

import (
	"context"
	"encoding/json"
	"io"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"
)

type updateTransport func(*http.Request) (*http.Response, error)

func (f updateTransport) RoundTrip(req *http.Request) (*http.Response, error) { return f(req) }

type onUpdateRead func()

func (f onUpdateRead) Read([]byte) (int, error) {
	f()
	return 0, io.EOF
}

func TestUpdateRejectsSessionRevokedDuringConfirmation(t *testing.T) {
	server := newWebServer(seedLegacyHTTPAccount(t, accountHTTPLegacyPassword))
	client := accountHTTPClient{handler: server.handler()}
	admin, _ := client.login(t, "admin", accountHTTPLegacyPassword, administrator)
	body := io.MultiReader(strings.NewReader(`{"version":"v0.6.4"}`), onUpdateRead(func() {
		server.Lock()
		delete(server.sessions, admin.cookie.Value)
		server.Unlock()
	}))
	admin.call(t, "POST", "/api/v1/updates/install", body, 401)
}

func TestReleaseOrdering(t *testing.T) {
	for _, tc := range []struct {
		candidate, installed string
		want                 bool
	}{
		{"v0.6.10", "v0.6.9", true}, {"v1.0.0", "v0.99.99", true},
		{"v0.6.2", "v0.6.3", false}, {"v0.6.3", "v0.6.3", false},
		{"v1.0.0-beta", "v0.6.3", false}, {"v1.01.0", "v1.0.2", false},
		{"v1.2.3/../x", "v0.6.3", false}, {"v0.7.0", "unknown", false},
	} {
		if got := newerRelease(tc.candidate, tc.installed); got != tc.want {
			t.Fatalf("newerRelease(%q, %q) = %v", tc.candidate, tc.installed, got)
		}
	}
}

func releaseResponse(code int, payload string) *http.Response {
	return &http.Response{StatusCode: code, Body: io.NopCloser(strings.NewReader(payload))}
}

func TestAutomaticUpdateChecks(t *testing.T) {
	dir := t.TempDir()
	u := newUpdateManager(dir)
	u.current = "v0.6.3"
	calls := 0
	u.client.Transport = updateTransport(func(r *http.Request) (*http.Response, error) {
		calls++
		if r.URL.String() != updateEndpoint || r.Header.Get("Authorization") != "" || r.Header.Get("Cookie") != "" {
			t.Fatal("only request the public latest release")
		}
		return releaseResponse(200, `{"tag_name":"v0.6.10","draft":false,"prerelease":false}`), nil
	})
	auto := func() {
		if code := u.check(context.Background(), true); code != "" {
			t.Fatal(code)
		}
	}
	auto()
	if calls != 0 {
		t.Fatal("auto checks must be opt-in")
	}
	u.prefs.Automatic = true
	auto()
	auto()
	if calls != 1 || u.prefs.Latest != "v0.6.10" || u.prefs.CheckedAt == 0 {
		t.Fatalf("unexpected check result: %d %+v", calls, u.prefs)
	}
	if prefs := newUpdateManager(dir).prefs; prefs != u.prefs {
		t.Fatal("lost preferences on restart")
	}
	u.prefs.CheckedAt -= 86401
	u.attempt = time.Time{}
	auto()
	if calls != 2 {
		t.Fatal("did not refresh after a day")
	}
	for _, bad := range []string{
		`{"tag_name":"v0.7.0","draft":true}`, `{"tag_name":"v1.0.0","prerelease":true}`,
		`{"tag_name":"main"}`, `<html>maintenance</html>`, strings.Repeat("x", 512*1024+1),
	} {
		u.client.Transport = updateTransport(func(*http.Request) (*http.Response, error) {
			return releaseResponse(200, bad), nil
		})
		if _, code := u.latest(context.Background()); code != "invalid" {
			t.Fatal("unexpected response must never produce an update")
		}
	}
	u.client.Transport = updateTransport(func(*http.Request) (*http.Response, error) {
		return releaseResponse(429, ""), nil
	})
	u.attempt = time.Time{}
	if code := u.check(context.Background(), false); code != "retry" {
		t.Fatal(code)
	}
	if _, code := u.start(context.Background(), "v0.6.10"); code != "changed" {
		t.Fatal("stale result used for install")
	}
}

func TestUpdateCheckDoesNotWriteWhileUpdateDirectoryIsLocked(t *testing.T) {
	u := newUpdateManager(t.TempDir())
	u.runDir = t.TempDir()
	u.current = "v0.6.3"
	u.prefs.Automatic = true
	u.client.Transport = updateTransport(func(*http.Request) (*http.Response, error) {
		return releaseResponse(200, `{"tag_name":"v0.6.4","draft":false,"prerelease":false}`), nil
	})
	lock, err := tryRestoreLock(u.runDir, syscall.LOCK_EX)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = lock.Close() })
	if code := u.check(context.Background(), true); code != "busy" {
		t.Fatalf("expected the scheduled check to defer writing, got %q", code)
	}
	if _, err := os.Stat(filepath.Join(u.dir, updateSettings)); !os.IsNotExist(err) {
		t.Fatalf("scheduled check attempted to persist its result under an exclusive lock: %v", err)
	}
	if err := lock.Close(); err != nil {
		t.Fatal(err)
	}
	if code := u.check(context.Background(), true); code != "" || u.prefs.Latest != "v0.6.4" {
		t.Fatalf("scheduled check did not resume: %q, %+v", code, u.prefs)
	}
}

func TestUpdateHTTP(t *testing.T) {
	server := newWebServer(seedLegacyHTTPAccount(t, accountHTTPLegacyPassword))
	u := server.updates
	u.runDir = filepath.Join(t.TempDir(), "not-mounted")
	u.current = "v0.6.3"
	u.client.Transport = updateTransport(func(*http.Request) (*http.Response, error) {
		return releaseResponse(200, `{"tag_name":"v0.6.4","draft":false,"prerelease":false}`), nil
	})
	const path = "/api/v1/updates"
	client := accountHTTPClient{handler: server.handler()}
	client.call(t, "GET", path, nil, 401)
	admin, _ := client.login(t, "admin", accountHTTPLegacyPassword, administrator)
	admin.create(t, "operator", "moderator-password", moderator)
	reader, _ := client.login(t, "operator", "moderator-password", moderator)
	for _, tc := range [][2]string{{"GET", ""}, {"PUT", ""}, {"POST", "/check"}, {"POST", "/install"}} {
		reader.call(t, tc[0], path+tc[1], object{}, 403)
	}
	admin.call(t, "PUT", path, object{}, 400)
	admin.call(t, "PUT", path, object{"automatic": true}, 200)
	if !newUpdateManager(server.authDir).prefs.Automatic || u.prefs.Latest != "" {
		t.Fatal("enabling the schedule must not install or fake a result")
	}
	u.runDir = t.TempDir()
	admin.call(t, "POST", path+"/check", object{"url": "https://example.org"}, 400)
	admin.call(t, "POST", path+"/check", object{}, 200)
	target := object{"version": "v0.6.4"}
	admin.call(t, "POST", path+"/install", target, 409) // no host socket
	lock, err := tryRestoreLock(u.runDir, syscall.LOCK_EX)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = lock.Close() })
	admin.call(t, "PUT", path, object{"automatic": false}, 409)
	admin.call(t, "POST", "/api/v1/backup/export", object{}, 409)
	admin.call(t, "GET", path, nil, 200)
	if err := lock.Close(); err != nil {
		t.Fatal(err)
	}
	listener, err := net.Listen("unix", filepath.Join(u.runDir, "control.sock"))
	if err != nil {
		t.Fatal(err)
	}
	defer listener.Close()
	var state struct {
		Available, Automatic, CanInstall bool
		Current, Latest                  string
	}
	w := admin.call(t, "GET", path, nil, 200)
	if err := json.Unmarshal(w.Body.Bytes(), &state); err != nil || !state.Available || !state.CanInstall ||
		!state.Automatic || state.Current != "v0.6.3" || state.Latest != "v0.6.4" {
		t.Fatalf("state = %+v, %v", state, err)
	}
	admin.call(t, "POST", path+"/install", object{"version": "v0.6.5"}, 409)
	admin.call(t, "POST", path+"/install", object{"version": "v0.6.4", "command": "ignored"}, 400)
	go func() {
		conn, err := listener.Accept()
		if err != nil {
			return
		}
		defer conn.Close()
		var request map[string]string
		if json.NewDecoder(conn).Decode(&request) == nil {
			_, _ = io.WriteString(conn, "{\"accepted\":false,\"error\":\"manual\"}\n")
		}
	}()
	var rejected struct{ Error string }
	decodeAccountHTTPResponse(t, admin.call(t, "POST", path+"/install", target, 409), &rejected)
	if rejected.Error != "manual" {
		t.Fatalf("unexpected response for an incompatible installation: %q", rejected.Error)
	}
	go func() {
		conn, err := listener.Accept()
		if err != nil {
			return
		}
		defer conn.Close()
		var request map[string]string
		if json.NewDecoder(conn).Decode(&request) != nil || len(request) != 2 ||
			request["version"] != "v0.6.4" || !updateID.MatchString(request["id"]) {
			return
		}
		_, _ = io.WriteString(conn, "{\"accepted\":true}\n")
	}()
	var job updateJob
	decodeAccountHTTPResponse(t, admin.call(t, "POST", path+"/install", target, 202), &job)
	if !updateID.MatchString(job.ID) || job.Phase != "queued" {
		t.Fatal(job)
	}
	job.Phase, job.Percent = "health", 90
	raw, _ := json.Marshal(job)
	if err = os.WriteFile(filepath.Join(u.runDir, "status.json"), raw, 0644); err != nil {
		t.Fatal(err)
	}
	var got updateJob
	decodeAccountHTTPResponse(t, client.call(t, "GET", "/update-progress/"+job.ID, nil, 200), &got)
	if got != job {
		t.Fatal(got)
	}
	client.call(t, "GET", "/update-progress/"+strings.Repeat("a", 32), nil, 404)
	client.call(t, "GET", "/update-progress/invalid", nil, 404)
}
