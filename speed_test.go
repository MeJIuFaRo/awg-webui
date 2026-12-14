package main

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestSpeedHandlers(t *testing.T) {
	mux := http.NewServeMux()
	registerSpeed(mux)
	for _, tc := range []struct {
		path, body string
		status     int
	}{
		{"ping", "", 204}, {"download?bytes=8192", "", 200}, {"download?bytes=0", "", 400}, {"download?bytes=16777217", "", 400}, {"upload", "sample", 204}, {"upload", "", 400},
	} {
		method := "GET"
		if tc.path == "upload" {
			method = "POST"
		}
		req := httptest.NewRequest(method, "/api/v1/speed/"+tc.path, strings.NewReader(tc.body))
		req.Header.Set("Content-Type", "application/octet-stream")
		w := httptest.NewRecorder()
		mux.ServeHTTP(w, req)
		if w.Code != tc.status {
			t.Errorf("%s: %d", tc.path, w.Code)
		}
		if tc.status == 200 && (w.Body.Len() != 8192 || w.Header().Get("Content-Encoding") != "identity") {
			t.Fatal("wrong transfer")
		}
		w = httptest.NewRecorder()
		req.Header.Set("X-AWG", "1")
		(&webServer{}).handler().ServeHTTP(w, req)
		if w.Code != 401 {
			t.Fatal("unauthenticated speed test")
		}
	}
	r := httptest.NewRequest("POST", "/api/v1/speed/upload", strings.NewReader("a"))
	r.ContentLength = 8<<20 + 1
	r.Header.Set("Content-Type", "application/octet-stream")
	w := httptest.NewRecorder()
	mux.ServeHTTP(w, r)
	if w.Code != 413 {
		t.Fatal("oversized upload")
	}
}
