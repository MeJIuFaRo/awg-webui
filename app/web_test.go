package main

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestUIBuildIndex(t *testing.T) {
	dir := t.TempDir()
	index := filepath.Join(dir, "index.html")
	if err := os.WriteFile(index, []byte(`<html lang="en"><head><title>AWG</title></head></html>`), 0600); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(dir, "ui-build")
	if readUIBuild(path) != "" {
		t.Fatal("missing build file should disable update detection")
	}
	id := strings.Repeat("0123abcd", 8)
	for _, tc := range []struct{ file, want string }{
		{id + "\n", id}, {"", ""}, {id[:63], ""}, {id + "0", ""},
		{strings.ToUpper(id), ""}, {id[:62] + `">`, ""}, {id + "\r\nX-Header: value", ""},
	} {
		if err := os.WriteFile(path, []byte(tc.file), 0600); err != nil {
			t.Fatal(err)
		}
		build := readUIBuild(path)
		if build != tc.want {
			t.Fatalf("readUIBuild(%q) = %q, want %q", tc.file, build, tc.want)
		}
		for _, lang := range []string{"en", "ru"} {
			w := httptest.NewRecorder()
			panelIndex(index, lang, build)(w, httptest.NewRequest("GET", "/", nil))
			meta := ""
			if tc.want != "" {
				meta = `<meta name="awg-ui-build" content="` + tc.want + `">`
			}
			want := `<html lang="` + lang + `"><head>` + meta + `<title>AWG</title></head></html>`
			if w.Code != 200 || w.Body.String() != want {
				t.Fatalf("index for %q, %q: %d %q", tc.file, lang, w.Code, w.Body.String())
			}
		}
	}
}

func TestUIBuildResponses(t *testing.T) {
	agent := http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		respond(w, 200, object{"uiBuild": "from-agent", "version": "test"})
	})
	client := &http.Client{Transport: journalTransport{agent}}
	for _, build := range []string{"", strings.Repeat("ab", 32)} {
		s := newWebServer(t.TempDir())
		s.uiBuild = build
		h := s.handler()
		for path, code := range map[string]int{"/health": 200, "/api/v1/status": 401, "/missing.js": 404} {
			w := httptest.NewRecorder()
			h.ServeHTTP(w, httptest.NewRequest("GET", path, nil))
			headers := w.Result().Header
			if w.Code != code || headers.Get("X-AWG-UI-Build") != build {
				t.Errorf("%s: %d %v", path, w.Code, headers)
			}
			// http.FileServer can remove cache headers for missing static files.
			if (path == "/health" || strings.HasPrefix(path, "/api/")) && headers.Get("Cache-Control") != "no-store" {
				t.Errorf("%s: expected Cache-Control: no-store, got %v", path, headers)
			}
		}
		w := httptest.NewRecorder()
		s.proxy(client)(w, httptest.NewRequest("GET", "/api/v1/status", nil))
		var status object
		if w.Code != 200 || json.Unmarshal(w.Body.Bytes(), &status) != nil || status["version"] != "test" {
			t.Fatalf("status: %d %s", w.Code, w.Body.String())
		}
		if got, ok := status["uiBuild"]; ok != (build != "") || ok && got != build {
			t.Errorf("uiBuild = %v, want %q", got, build)
		}
	}
}
