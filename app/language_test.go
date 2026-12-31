package main

import (
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"
)

func TestPanelLanguage(t *testing.T) {
	index := filepath.Join(t.TempDir(), "index.html")
	if err := os.WriteFile(index, []byte(`<html lang="en"><body>AWG</body></html>`), 0600); err != nil {
		t.Fatal(err)
	}
	for value, want := range map[string]string{
		"": "en", "EN": "en", "RU": "ru", " ru ": "ru", "fr": "en", `ru"><script>`: "en",
	} {
		mux := http.NewServeMux()
		mux.HandleFunc("GET /{$}", panelIndex(index, value, ""))
		w := httptest.NewRecorder()
		mux.ServeHTTP(w, httptest.NewRequest("GET", "/", nil))
		if w.Code != 200 || w.Header().Get("Content-Language") != want ||
			w.Body.String() != `<html lang="`+want+`"><body>AWG</body></html>` {
			t.Errorf("language %q: %d %q", value, w.Code, w.Body.String())
		}
	}
}
