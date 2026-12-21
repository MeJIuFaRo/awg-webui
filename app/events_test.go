package main

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"
)

func testJournal(t *testing.T, dir, zone string) *journal {
	t.Helper()
	j, err := openJournal(dir, zone)
	if err != nil {
		t.Fatal(err)
	}
	return j
}

func journalAPI(t *testing.T, j *journal, method, path, body string, want int) map[string]any {
	t.Helper()
	w := httptest.NewRecorder()
	r := httptest.NewRequest(method, "/api/v1/"+path, strings.NewReader(body))
	r.Header.Set("X-Panel-Account", primaryID)
	r.Header.Set("X-Panel-Role", administrator)
	j.handler().ServeHTTP(w, r)
	if w.Code != want {
		t.Fatalf("%s %s: %d instead of %d: %s", method, path, w.Code, want, w.Body.String())
	}
	var v map[string]any
	if err := json.Unmarshal(w.Body.Bytes(), &v); err != nil {
		t.Fatal(err)
	}
	return v
}

func TestJournalDefaultsAndPagination(t *testing.T) {
	dir := t.TempDir()
	j := testJournal(t, dir, "Europe/Moscow")
	now := time.Now()
	for i, level := range []string{"DEBUG", "WARNING", "INFO", "ERROR", "WARNING"} {
		if err := j.write(eventRecord{Time: now.UnixMilli(), Level: level, Service: "edge", Message: fmt.Sprintf("TEST %d", i)}, now); err != nil {
			t.Fatal(err)
		}
	}
	get := func(q string) map[string]any { return journalAPI(t, j, "GET", "events"+q, "", 200) }
	v := get("?limit=2")
	rows := v["events"].([]any)
	if len(rows) != 2 || v["more"] != true || rows[0].(map[string]any)["message"] != "TEST 4" {
		t.Fatal(v)
	}
	id := int64(rows[1].(map[string]any)["id"].(float64))
	v = get(fmt.Sprintf("?before=%d", id))
	if v["more"] != false || len(v["events"].([]any)) != 1 || v["events"].([]any)[0].(map[string]any)["message"] != "TEST 1" {
		t.Fatal(v)
	}
	for _, q := range []string{"?before=-1", "?limit=201"} {
		journalAPI(t, j, "GET", "events"+q, "", 400)
	}
	for _, p := range j.files {
		b, err := os.ReadFile(p)
		if err != nil || strings.Contains(string(b), "DEBUG") || strings.Contains(string(b), "INFO") {
			t.Fatal("disabled levels on disk")
		}
	}
}

func TestJournalPublishesUpdaterEvent(t *testing.T) {
	j := testJournal(t, t.TempDir(), "UTC")
	entry, ok := parseEvent(eventPacket(27, "awg-ui-updater", "WARNING Update phase=rollback"), eventParseNow)
	if !ok {
		t.Fatal("updater event was rejected")
	}
	if err := j.write(entry, eventParseNow); err != nil {
		t.Fatal(err)
	}
	page := journalAPI(t, j, "GET", "events", "", 200)
	if !slices.Contains(page["services"].([]any), "updater") {
		t.Fatalf("updater missing from journal sources: %v", page["services"])
	}
	rows := page["events"].([]any)
	if len(rows) != 1 {
		t.Fatalf("expected one event, got %v", rows)
	}
	row := rows[0].(map[string]any)
	if row["service"] != "updater" || row["message"] != "Update phase=rollback" || row["level"] != "WARNING" {
		t.Fatalf("unexpected updater event: %v", row)
	}
}

func TestJournalRotation(t *testing.T) {
	for _, mode := range []string{"size", "time"} {
		t.Run(mode, func(t *testing.T) {
			dir := t.TempDir()
			j := testJournal(t, dir, "UTC")
			body := fmt.Sprintf(`{"levels":["DEBUG"],"rotation":%q,"sizeMB":1,"hours":1}`, mode)
			journalAPI(t, j, "PUT", "settings/logging", body, 200)
			now := time.Now().Add(-6 * time.Hour)
			for i := 0; i < 5; i++ {
				count := 1
				if mode == "size" {
					count = 520
				}
				for k := 0; k < count; k++ {
					if err := j.write(eventRecord{Time: now.UnixMilli(), Level: "DEBUG", Service: "awg", Message: strings.Repeat("x", 1980) + fmt.Sprint(i, k)}, now); err != nil {
						t.Fatal(err)
					}
				}
				now = now.Add(time.Hour)
			}
			if len(j.files) != 3 {
				t.Fatal("rotation", len(j.files))
			}
			j = testJournal(t, dir, "UTC")
			if j.config.Logging.Rotation != mode || len(j.files) != 3 {
				t.Fatal("restart lost settings or archives")
			}
			for _, p := range j.files {
				fi, e := os.Stat(p)
				if e != nil || fi.Size() > 1<<20 || fi.Mode().Perm() != 0600 {
					t.Fatal(p, e)
				}
			}
			v := journalAPI(t, j, "GET", "events?limit=200", "", 200)
			if mode == "time" && len(v["events"].([]any)) != 3 {
				t.Fatal("expired files included")
			}
			if mode == "size" && (len(v["events"].([]any)) != 200 || v["more"] != true) {
				t.Fatal("read across blocks")
			}
			all, _ := filepath.Glob(filepath.Join(dir, "*.jsonl"))
			if len(all) != 3 {
				t.Fatal("retention", len(all))
			}
		})
	}
}
func TestJournalConfigAndDefaultZone(t *testing.T) {
	dir := t.TempDir()
	j := testJournal(t, dir, "Europe/Moscow")
	get := func() map[string]any { return journalAPI(t, j, "GET", "time", "", 200) }
	if v := get(); v["timeZone"] != "Europe/Moscow" || v["useDefaultTimeZone"] != true || v["ntpEnabled"] != false {
		t.Fatal(v)
	}
	for _, b := range []string{`{"levels":[],"rotation":"size","sizeMB":10,"hours":2}`, `{"levels":["DEBUG","DEBUG"],"rotation":"size","sizeMB":10,"hours":24}`, `{"levels":["INFO"],"rotation":"time","sizeMB":10,"hours":0}`, `{"levels":["TRACE"],"rotation":"size","sizeMB":10,"hours":24}`} {
		journalAPI(t, j, "PUT", "settings/logging", b, 400)
	}
	for _, zone := range []string{"Bad/Zone", "Asia/Tokyo", ""} {
		code := 200
		if zone == "Bad/Zone" {
			code = 400
		}
		journalAPI(t, j, "PUT", "time", fmt.Sprintf(`{"timeZone":%q,"ntpEnabled":false,"ntpServer":"time.cloudflare.com"}`, zone), code)
		j = testJournal(t, dir, "Europe/Berlin")
		v := get()
		if zone == "Asia/Tokyo" && (v["timeZone"] != zone || v["useDefaultTimeZone"] != false) {
			t.Fatal(v)
		}
		if zone == "" && (v["timeZone"] != "Europe/Berlin" || v["useDefaultTimeZone"] != true) {
			t.Fatal(v)
		}
	}
	journalAPI(t, j, "POST", "time/sync", "{}", 400)
	if _, err := j.page(context.Background(), eventQuery{limit: 50}); err != nil {
		t.Fatal(err)
	}
}

func TestEventAccess(t *testing.T) {
	for _, path := range []string{"GET /api/v1/settings/logging", "PUT /api/v1/settings/logging", "POST /api/v1/time/sync", "DELETE /api/v1/events", "POST /api/v1/events"} {
		if moderatorRoute(path) {
			t.Fatal(path)
		}
	}
	if !moderatorRoute("GET /api/v1/time") || !moderatorRoute("PUT /api/v1/time") || !moderatorRoute("GET /api/v1/events") {
		t.Fatal("moderator needs display time")
	}
	s := newWebServer(t.TempDir())
	w := httptest.NewRecorder()
	s.handler().ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/api/v1/events", nil))
	if w.Code != 401 {
		t.Fatal(w.Code)
	}
}

func TestPersonalTimeZones(t *testing.T) {
	dir := t.TempDir()
	j := testJournal(t, dir, "Europe/Moscow")
	zone := func(id, body string, want int) map[string]any {
		t.Helper()
		method := "GET"
		if body != "" {
			method = "PUT"
		}
		req := httptest.NewRequest(method, "/api/v1/time", strings.NewReader(body))
		req.Header.Set("X-Panel-Account", id)
		req.Header.Set("X-Panel-Role", moderator)
		out := httptest.NewRecorder()
		j.handler().ServeHTTP(out, req)
		if out.Code != want {
			t.Fatalf("expected %d, got %d", want, out.Code)
		}
		var got map[string]any
		if err := json.Unmarshal(out.Body.Bytes(), &got); err != nil {
			t.Fatal(err)
		}
		return got
	}
	journalAPI(t, j, "PUT", "time", `{"timeZone":"UTC","ntpEnabled":true,"ntpServer":"time.google.com"}`, 200)
	if zone("one", "", 200)["timeZone"] != "Europe/Moscow" {
		t.Fatal("did not default to TZ")
	}
	zone("one", `{"timeZone":"Asia/Tokyo"}`, 200)
	zone("one", `{"timeZone":"UTC","ntpEnabled":false}`, 403)
	zone("one", `{"timeZone":"UTC","id":"two"}`, 400)
	j = testJournal(t, dir, "Europe/Berlin")
	if zone("one", "", 200)["timeZone"] != "Asia/Tokyo" || zone("two", "", 200)["timeZone"] != "Europe/Berlin" {
		t.Fatal("time zones not isolated")
	}
	admin := journalAPI(t, j, "GET", "time", "", 200)
	if admin["timeZone"] != "UTC" || admin["ntpEnabled"] != true || admin["ntpServer"] != "time.google.com" {
		t.Fatal("global change by moderator")
	}
	if zone("one", `{"timeZone":""}`, 200)["timeZone"] != "Europe/Berlin" {
		t.Fatal("cannot restore .env default")
	}
}

// Use the same login, middleware and proxy as the browser. The in-memory
// transport is the only substitute for the private journal socket.
type journalTransport struct{ handler http.Handler }

func (tr journalTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	out := httptest.NewRecorder()
	tr.handler.ServeHTTP(out, req)
	return out.Result(), nil
}

func TestEventSessionIsolation(t *testing.T) {
	store := testJournal(t, t.TempDir(), "Europe/Moscow")
	web := newWebServer(seedLegacyHTTPAccount(t, accountHTTPLegacyPassword))
	mux := http.NewServeMux()
	web.registerAccounts(mux)
	client := &http.Client{Transport: journalTransport{store.handler()}}
	for _, p := range eventRoutes {
		mux.HandleFunc(p, web.proxy(client))
	}
	anon := accountHTTPClient{handler: web.authorize(mux)}
	admin, _ := anon.login(t, "admin", accountHTTPLegacyPassword, administrator)
	admin.create(t, "reader", "test-only-reader", moderator)
	reader, _ := anon.login(t, "reader", "test-only-reader", moderator)
	for _, p := range []string{"settings/logging", "time/sync"} {
		verb := "PUT"
		if p == "time/sync" {
			verb = "POST"
		}
		reader.call(t, verb, "/api/v1/"+p, object{}, 403)
	}
	// Browser-supplied identity headers and query strings cannot select another account.
	for _, payload := range []object{{"timeZone": "UTC", "ntpEnabled": true}, {"timeZone": "UTC"}} {
		req := reader.request(t, "PUT", "/api/v1/time?id=admin", payload)
		req.Header.Set("X-Panel-Account", primaryID)
		req.Header.Set("X-Panel-Role", administrator)
		got := httptest.NewRecorder()
		reader.handler.ServeHTTP(got, req)
		want := 200
		if len(payload) > 1 {
			want = 403
		}
		if got.Code != want {
			t.Fatalf("spoofed headers: got %d want %d", got.Code, want)
		}
	}
	for _, test := range []struct {
		client accountHTTPClient
		zone   string
	}{{admin, "Europe/Moscow"}, {reader, "UTC"}} {
		resp := test.client.call(t, "GET", "/api/v1/time", nil, 200)
		var v map[string]any
		if err := json.Unmarshal(resp.Body.Bytes(), &v); err != nil || v["timeZone"] != test.zone {
			t.Fatal(v, err)
		}
		if test.zone == "UTC" && v["ntpServer"] != nil {
			t.Fatal("moderator got NTP settings")
		}
	}
	for i := 0; i < 3; i++ {
		now := time.Now()
		if err := store.write(eventRecord{Level: "ERROR", Time: now.UnixMilli(), Service: "awg", Message: fmt.Sprint(i)}, now); err != nil {
			t.Fatal(err)
		}
	}
	var page eventPage
	decodeAccountHTTPResponse(t, reader.call(t, "GET", "/api/v1/events?limit=1", nil, 200), &page)
	if !page.More || len(page.Events) != 1 || page.Events[0].Message != "2" {
		t.Fatal("bad page", page)
	}
}
