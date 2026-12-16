package main

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"testing"
	"time"
)

func TestTrafficMetricsSnapshot(t *testing.T) {
	store, err := openStore(filepath.Join(t.TempDir(), "peers.db"), "")
	if err != nil {
		t.Fatal(err)
	}
	defer store.db.Close()
	_, err = store.db.Exec(`INSERT INTO clients(id,name,ip,enabled,filter,private_key,public_key,preshared_key) VALUES
		('one','Alice','10.8.1.2',1,1,'private-one','public-one','psk-one'),
		('two','Bob','10.8.1.3',0,1,'private-two','public-two','psk-two')`)
	if err != nil {
		t.Fatal(err)
	}
	a := &agent{s: store}
	for _, tc := range []struct {
		counters string
		code     int
		clients  string
	}{
		{"public-one\t12\t34\n", http.StatusOK, `[{"id":"one","enabled":true,"rx":12,"tx":34},{"id":"two","enabled":false,"rx":0,"tx":0}]`},
		{"public-one\t0\t0\n", http.StatusOK, `[{"id":"one","enabled":true,"rx":0,"tx":0},{"id":"two","enabled":false,"rx":0,"tx":0}]`},
		{"public-two\t12\t34\n", http.StatusServiceUnavailable, ""},
		{"", http.StatusServiceUnavailable, ""},
		{"public-one\tbad\t34\n", http.StatusServiceUnavailable, ""},
	} {
		w := httptest.NewRecorder()
		r := httptest.NewRequest(http.MethodGet, metricsPath, nil)
		a.serveTrafficSnapshot(w, r, time.Now(), func(field string) (string, error) {
			if field != "transfer" {
				t.Fatalf("read unrelated AWG field %q", field)
			}
			return tc.counters, nil
		})
		if w.Code != tc.code {
			t.Fatalf("counters %q: got status %d, want %d", tc.counters, w.Code, tc.code)
		}
		if tc.code == http.StatusOK {
			var result map[string]json.RawMessage
			var uptime int64
			if err := json.Unmarshal(w.Body.Bytes(), &result); err != nil || len(result) != 3 || string(result["healthy"]) != "true" ||
				json.Unmarshal(result["uptime"], &uptime) != nil || uptime < 0 || string(result["clients"]) != tc.clients {
				t.Fatalf("unexpected snapshot %s", w.Body.String())
			}
		}
	}
}
