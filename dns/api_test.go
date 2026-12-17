package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func testService(t *testing.T, dir string) *service {
	t.Helper()
	s, err := openService(dir, "172.29.172.254", config{UpdateTime: "04:30", Lists: []source{}, Rules: []rule{}})
	if err != nil {
		t.Fatal(err)
	}
	s.fetch = func(context.Context, string, int64) (string, error) {
		return "", errors.New("no download in tests")
	}
	t.Cleanup(func() { s.current().router.close() })
	return s
}

func request(t *testing.T, h http.Handler, method, path, body string, status int) string {
	t.Helper()
	w := httptest.NewRecorder()
	r := httptest.NewRequest(method, path, strings.NewReader(body))
	h.ServeHTTP(w, r)
	if w.Code != status || !json.Valid(w.Body.Bytes()) {
		t.Fatalf("%s %s: got %d %q, want JSON %d", method, path, w.Code, w.Body.String(), status)
	}
	return w.Body.String()
}

func TestControlAndPersistence(t *testing.T) {
	dir := t.TempDir()
	s := testService(t, dir)
	h := s.control()
	request(t, h, "GET", "/health", "", 200)
	if body := request(t, h, "GET", "/counters", "", 200); strings.TrimSpace(body) != `{"blocked":0,"queries":0}` {
		t.Fatal("expected only numeric diagnostic counters")
	}
	request(t, h, "PATCH", apiRoot, `{"enabled":true,"updateTime":"03:09"}`, 200)
	request(t, h, "PATCH", apiRoot, `{"enabled":false,"updateTime":"25:00"}`, 400)
	first := request(t, h, "POST", apiRoot+"/lists", `{"name":"first","text":"block.example"}`, 200)
	if strings.Contains(first, "block.example") || strings.Contains(first, "digest") {
		t.Fatal("filter internals exposed in JSON")
	}
	request(t, h, "POST", apiRoot+"/lists", `{"name":"second","text":"||ads.example^"}`, 200)
	cfg := s.current().cfg
	a, b := cfg.Lists[0].ID, cfg.Lists[1].ID
	request(t, h, "PUT", apiRoot+"/order", fmt.Sprintf(`{"ids":[%q,%q]}`, b, b), 400)
	request(t, h, "PUT", apiRoot+"/order", fmt.Sprintf(`{"ids":[%q,%q]}`, b, a), 200)
	request(t, h, "PATCH", apiRoot+"/lists/"+a, `{"text":"<html>"}`, 400)
	request(t, h, "PATCH", apiRoot+"/lists/"+a, `{"enabled":false}`, 200)
	request(t, h, "PUT", apiRoot+"/rules", `{"rules":[{"domain":"*.ROUTE.EXAMPLE.","upstreams":["tcp://1.1.1.1"]}]}`, 200)
	request(t, h, "PUT", apiRoot+"/rules", `{"rules":[{"domain":"example","upstreams":["file:///bad"]}]}`, 400)
	request(t, h, "PUT", apiRoot+"/rules", `{}`, 400)
	request(t, h, "PUT", "/exemptions", `{"ips":["10.1.1.1"]}`, 200)
	request(t, h, "PUT", "/exemptions", `{"ips":["invalid"]}`, 400)
	request(t, h, "PUT", "/exemptions", `{}`, 400)
	request(t, h, "POST", apiRoot+"/check", `{"ip":"10.1.1.2","domain":"ads.example","type":"unknown"}`, 400)
	check := request(t, h, "POST", apiRoot+"/check", `{"ip":"10.1.1.2","domain":"A.Ads.Example.","type":"A"}`, 200)
	var out result
	if err := json.Unmarshal([]byte(check), &out); err != nil || !out.Blocked || !out.Filtered ||
		out.List != "second" || out.Rcode != "NXDOMAIN" || out.Rule != "" || out.Upstream != "" || out.BlockedCNAME != "" {
		t.Fatalf("check: %s (%v)", check, err)
	}

	s2 := testService(t, dir)
	after := s2.current().cfg
	if !after.Enabled || after.UpdateTime != "03:09" || after.Lists[0].ID != b ||
		after.Lists[1].Enabled || after.Lists[1].Count != 1 || after.Rules[0].ID == "" ||
		!after.Rules[0].Enabled || !(*s2.exempt.Load())[netip.MustParseAddr("10.1.1.1")] {
		t.Fatal("failed to restore a committed configuration")
	}
	files, _ := os.ReadDir(dir)
	request(t, s2.control(), "DELETE", apiRoot+"/lists/"+a, "", 200)
	remaining, _ := os.ReadDir(dir)
	if len(remaining) != len(files)-1 {
		t.Fatal("unused list blob was not pruned")
	}
	request(t, s2.control(), "DELETE", apiRoot+"/lists/"+a, "", 404)
}

func TestRefreshIndependentAndShrink(t *testing.T) {
	dir := t.TempDir()
	s := testService(t, dir)
	h := s.control()
	s.fetch = func(context.Context, string, int64) (string, error) {
		return "a.example\nb.example\nc.example\n", nil
	}
	for i := 1; i <= 2; i++ {
		request(t, h, "POST", apiRoot+"/lists", fmt.Sprintf(`{"name":"src%d","url":"https://example.com/%d"}`, i, i), 200)
	}
	old := s.current().cfg.Lists
	s.fetch = func(_ context.Context, raw string, _ int64) (string, error) {
		if strings.HasSuffix(raw, "/1") {
			return "<html>error</html>", nil
		}
		return "a.example", nil
	}
	request(t, h, "POST", apiRoot+"/refresh", `{}`, 200)
	after := testService(t, dir).current().cfg.Lists
	if after[0].Error == "" || after[0].Count != 3 || after[0].Updated != old[0].Updated ||
		after[0].Digest != old[0].Digest || after[1].Count != 1 || after[1].Error != "" {
		t.Fatalf("invalid refresh: %+v", after)
	}
	if err := os.WriteFile(filepath.Join(dir, after[0].Digest+".rules"), []byte("damaged"), 0600); err != nil {
		t.Fatal(err)
	}
	if _, err := openService(dir, "172.29.172.254", config{}); err == nil {
		t.Fatal("accepted corrupt snapshot")
	}
}

func TestStaleDownloadCannotOverwriteEdit(t *testing.T) {
	s := testService(t, t.TempDir())
	h := s.control()
	s.fetch = func(context.Context, string, int64) (string, error) {
		return "initial.example", nil
	}
	request(t, h, "POST", apiRoot+"/lists", `{"name":"u","url":"https://example.com/list"}`, 200)
	id := s.current().cfg.Lists[0].ID
	started, release := make(chan struct{}), make(chan struct{})
	s.fetch = func(context.Context, string, int64) (string, error) {
		close(started)
		<-release
		return "stale.example", nil
	}
	done := make(chan error, 1)
	go func() { done <- s.refresh(t.Context(), id, false) }()
	<-started
	request(t, h, "PUT", "/exemptions", `{"ips":["10.1.1.2"]}`, 200)
	request(t, h, "PATCH", apiRoot+"/lists/"+id, `{"text":"new.example"}`, 200)
	close(release)
	if err := <-done; !errors.Is(err, errListChanged) {
		t.Errorf("stale update: %v", err)
	}
	got := s.current().cfg.Lists[0]
	if got.URL != "" || !strings.Contains(got.body, "new.example") {
		t.Fatal("stale result replaced edited list")
	}
}

func TestHealthCheck(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "control.sock")
	if err := healthCheck(path); err == nil {
		t.Fatal("health check succeeded without server")
	}
	ln, err := net.Listen("unix", path)
	if err != nil {
		t.Fatal(err)
	}
	s := testService(t, dir)
	api := &http.Server{Handler: s.control()}
	defer api.Close()
	go func() { _ = api.Serve(ln) }()
	if err := healthCheck(path); err != nil {
		t.Fatal(err)
	}
}
