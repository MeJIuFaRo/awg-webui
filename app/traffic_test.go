package main

import (
	"crypto/sha256"
	"database/sql"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"
)

func TestTrafficRate(t *testing.T) {
	start := time.Unix(1_700_000_000, 0)
	end := start.Add(7500 * time.Millisecond)
	const large = 1 << 60
	first := trafficSample{start, 100, map[string]trafficCounters{
		"a": {large, 100}, "b": {200, large},
	}}
	second := trafficSample{end, 107, map[string]trafficCounters{
		"b": {2_500_200, large + 1_875_000}, "a": {large + 5_000_000, 100},
	}}
	if p := first.delta(second); p == nil || *p != (trafficPoint{end.UnixMilli(), 8, 2}) {
		t.Fatalf("unexpected Mbps over 7.5 seconds: %+v", p)
	}
	idle := trafficSample{end, 107, first.clients}
	if p := first.delta(idle); p == nil || p.RX != 0 || p.TX != 0 {
		t.Fatalf("missing measured idle interval: %+v", p)
	}
	for name, next := range map[string]trafficSample{
		"missing":        {},
		"no counters":    {end, 107, nil},
		"same timestamp": {start, 107, second.clients},
		"backwards":      {start.Add(-time.Second), 107, second.clients},
		"long gap":       {start.Add(19 * time.Second), 119, second.clients},
		"AWG restart":    {end, 2, second.clients},
		"client added":   {end, 107, map[string]trafficCounters{"a": {large, 100}, "b": {200, large}, "c": {large, large}}},
		"client removed": {end, 107, map[string]trafficCounters{"b": {200, large}}},
		"replacement":    {end, 107, map[string]trafficCounters{"a": {large, 100}, "c": {large, large}}},
		"RX reset":       {end, 107, map[string]trafficCounters{"a": {0, 100}, "b": {large, large}}},
		"TX reset":       {end, 107, map[string]trafficCounters{"a": {large, 100}, "b": {200, 0}}},
	} {
		t.Run(name, func(t *testing.T) {
			if p := first.delta(next); p != nil {
				t.Errorf("unexpected point %+v", p)
			}
		})
	}
	if (trafficSample{}).delta(second) != nil || (trafficSample{start, 100, nil}).delta(trafficSample{end, 107, nil}) != nil {
		t.Fatal("missing baseline produced a point")
	}
}

type trafficTransport func(*http.Request) (*http.Response, error)

func (f trafficTransport) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

func TestTrafficStatus(t *testing.T) {
	for _, tc := range []struct {
		body string
		code int
		ok   bool
	}{
		{`{"healthy":true,"uptime":60,"clients":[{"id":"ok","enabled":true,"rx":123,"tx":456,"name":"phone"},{"id":"off","enabled":false,"rx":12,"tx":34}]}`, 200, true},
		{`{"healthy":false,"uptime":60,"clients":[{"id":"ok","enabled":true,"rx":123,"tx":456}]}`, 200, false},
		{`{"healthy":true,"uptime":60,"clients":[{"id":"ok","enabled":true,"tx":456}]}`, 200, false},
		{`{"healthy":true,"uptime":60,"clients":[{"id":"ok","enabled":true,"rx":123,"tx":456}]}`, 503, false},
		{`{"healthy":true`, 200, false},
	} {
		client := &http.Client{Transport: trafficTransport(func(r *http.Request) (*http.Response, error) {
			deadline, ok := r.Context().Deadline()
			if !ok || time.Until(deadline) >= 6*time.Second || r.Method != "GET" || r.URL.Path != metricsPath {
				t.Fatal("unexpected agent request or missing deadline")
			}
			return &http.Response{StatusCode: tc.code, Body: io.NopCloser(strings.NewReader(tc.body))}, nil
		})}
		s := readTraffic(t.Context(), client)
		if tc.ok {
			if len(s.clients) != 1 || s.clients["ok"] != (trafficCounters{123, 456}) || s.uptime != 60 || s.at.IsZero() {
				t.Errorf("invalid sample %+v", s)
			}
		} else if len(s.clients) != 0 {
			t.Errorf("accepted unusable status %q", tc.body)
		}
	}
}

func TestTrafficRetention(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "traffic")
	h := &trafficHistory{path: filepath.Join(dir, "history.db")}
	defer h.close()
	ctx := t.Context()
	if _, err := h.open(); err == nil {
		t.Fatal("missing volume should fail")
	}
	if err := os.Mkdir(dir, 0700); err != nil {
		t.Fatal(err)
	}
	now := time.Now().UnixMilli()
	cutoff := now - (12 * time.Hour).Milliseconds()
	points := []trafficPoint{{cutoff, 1, 2}, {cutoff + 1, 3, 4}, {now, 5, 6}}
	for _, p := range points {
		if err := h.record(ctx, p.Time, &p); err != nil {
			t.Fatal(err)
		}
	}
	h.close()
	if info, err := os.Stat(h.path); err != nil || (runtime.GOOS != "windows" && info.Mode().Perm() != 0600) {
		t.Fatalf("history database permissions: %v, %v", info, err)
	}
	got, err := h.points(ctx, now, 0)
	if err != nil || !slices.Equal(got, points[1:]) {
		t.Fatalf("restart or 12h boundary: %+v, %v", got, err)
	}
	got, err = h.points(ctx, now, cutoff+1)
	if err != nil || !slices.Equal(got, points[2:]) {
		t.Fatalf("exclusive since: %+v, %v", got, err)
	}
	if err := h.record(ctx, now+1, nil); err != nil {
		t.Fatal(err)
	}
	db, err := h.open()
	if err != nil {
		t.Fatal(err)
	}
	var count int
	if err = db.QueryRow("SELECT count(*) FROM traffic").Scan(&count); err != nil || count != 1 {
		t.Fatalf("old rows survived pruning during an outage: %d, %v", count, err)
	}
}

func TestTrafficPausesForRestore(t *testing.T) {
	h := &trafficHistory{path: filepath.Join(t.TempDir(), "history.db")}
	defer h.close()
	ctx := t.Context()
	sample := trafficPoint{Time: time.Now().Add(-time.Minute).UnixMilli(), RX: 1}
	id := sha256.Sum256([]byte("alice"))
	if err := h.recordBatch(ctx, sample.Time, nil, clientRates{id: sample}); err != nil {
		t.Fatal(err)
	}
	restore := backupServices{guardDir: t.TempDir()}
	requests := 0
	client := &http.Client{Transport: trafficTransport(func(*http.Request) (*http.Response, error) {
		requests++
		return &http.Response{StatusCode: http.StatusOK, Body: io.NopCloser(strings.NewReader(`{"healthy":true,"uptime":60,"clients":[]}`))}, nil
	})}
	poll := func(wantRequests, wantRows int) {
		t.Helper()
		if _, err := h.collectSample(ctx, client, restore.guardDir, trafficSample{}); err != nil {
			t.Fatal(err)
		}
		points := h.clientPoints(ctx, "alice", time.Now().UnixMilli(), 0)
		if requests != wantRequests || len(points) != wantRows {
			t.Fatalf("got %d requests and %d samples, want %d and %d", requests, len(points), wantRequests, wantRows)
		}
	}
	lock, err := lockRestore(ctx, restore.guardDir)
	if err != nil {
		t.Fatal(err)
	}
	defer lock.Close()
	poll(0, 1)
	if err := restore.markRestore(); err != nil {
		t.Fatal(err)
	}
	if err := lock.Close(); err != nil {
		t.Fatal(err)
	}
	poll(0, 1) // Web exited during the restore, leaving its marker behind.
	if err := restore.clearRestoreMarker(); err != nil {
		t.Fatal(err)
	}
	poll(1, 0) // The empty client list is now committed and can prune history.
}

func TestTrafficAPI(t *testing.T) {
	j := &journal{traffic: trafficHistory{path: filepath.Join(t.TempDir(), "history.db")}}
	defer j.traffic.close()
	s := newWebServer(seedLegacyHTTPAccount(t, accountHTTPLegacyPassword))
	events := j.handler()
	s.eventsClient = &http.Client{Transport: trafficTransport(func(r *http.Request) (*http.Response, error) {
		w := httptest.NewRecorder()
		events.ServeHTTP(w, r)
		return w.Result(), nil
	})}
	handler := s.handler()
	for _, cookie := range []string{"", "expired"} {
		r := httptest.NewRequest("GET", "/api/v1/traffic", nil)
		if cookie != "" {
			r.AddCookie(&http.Cookie{Name: cookieName, Value: cookie})
		}
		w := httptest.NewRecorder()
		handler.ServeHTTP(w, r)
		if w.Code != http.StatusUnauthorized || w.Header().Get("Cache-Control") != "no-store" {
			t.Fatalf("unprotected response: %d", w.Code)
		}
	}
	anon := accountHTTPClient{handler: handler}
	admin, _ := anon.login(t, "admin", accountHTTPLegacyPassword, administrator)
	now := time.Now().UnixMilli()
	points := []trafficPoint{{now - 12_000, 3, 4}, {now - 6000, 0, 1}}
	for _, p := range points {
		if err := j.traffic.record(t.Context(), p.Time, &p); err != nil {
			t.Fatal(err)
		}
	}
	for _, tc := range []struct {
		query string
		want  []trafficPoint
	}{
		{"", points},
		{"?since=" + strconv.FormatInt(points[0].Time, 10), points[1:]},
		{"?since=" + strconv.FormatInt(now, 10), []trafficPoint{}},
		{"?since=", nil}, {"?since=abc", nil}, {"?since=-1", nil}, {"?since=1&since=2", nil},
		{"?minutes=", nil}, {"?minutes=720", nil}, {"?minutes=1440&since=0", nil},
		{"?minutes=1440&minutes=43200", nil},
	} {
		r := admin.request(t, "GET", "/api/v1/traffic"+tc.query, nil)
		w := admin.serve(r)
		if tc.want == nil {
			if w.Code != 400 {
				t.Errorf("invalid %q returned %d", tc.query, w.Code)
			}
			continue
		}
		var result struct {
			Now    int64
			StepMs int64
			Points []trafficPoint
		}
		if w.Code != 200 || json.Unmarshal(w.Body.Bytes(), &result) != nil || result.StepMs != 6000 || result.Now < now || result.Now > time.Now().UnixMilli() || result.Points == nil || !slices.Equal(result.Points, tc.want) {
			t.Errorf("unexpected response for %q: %d %s", tc.query, w.Code, w.Body.String())
		}
	}
}

func TestTrafficUpgrade(t *testing.T) {
	h := &trafficHistory{path: filepath.Join(t.TempDir(), "history.db")}
	defer h.close()
	ctx := t.Context()
	start := time.Now().Truncate(30 * time.Minute).Add(-time.Hour).UnixMilli()
	db, err := sql.Open("sqlite3", h.path)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec("CREATE TABLE traffic(time INTEGER PRIMARY KEY, rx REAL NOT NULL, tx REAL NOT NULL)"); err != nil {
		t.Fatal(err)
	}
	for _, p := range []trafficPoint{{start + 6000, 3, 0}, {start + 12000, 9, 6}, {start + 60000, 0, 0}} {
		if _, err := db.Exec("INSERT INTO traffic VALUES(?,?,?)", p.Time, p.RX, p.TX); err != nil {
			t.Fatal(err)
		}
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
	for range 2 {
		got, err := h.summary(ctx, start+60000, 24*time.Hour, time.Minute)
		want := []trafficPoint{{start + 12000, 6, 3}, {start + 60000, 0, 0}}
		if err != nil || !slices.Equal(got, want) {
			t.Fatalf("migrated minutes: %+v, %v", got, err)
		}
		h.close()
	}
	// Most minutes in this 10-minute bucket have no samples. Each real
	// observation, including the idle one, contributes exactly once.
	p := trafficPoint{start + 66000, 8, 2}
	for range 2 {
		if err := h.record(ctx, p.Time, &p); err != nil {
			t.Fatal(err)
		}
	}
	got, err := h.summary(ctx, p.Time, 7*24*time.Hour, 10*time.Minute)
	if err != nil || !slices.Equal(got, []trafficPoint{{p.Time, 5, 2}}) {
		t.Fatalf("duplicate or unweighted samples: %+v, %v", got, err)
	}
	raw, err := h.points(ctx, p.Time, 0)
	if err != nil || len(raw) != 4 {
		t.Fatalf("raw history changed on upgrade: %+v, %v", raw, err)
	}
}

func TestTrafficSummaryRetention(t *testing.T) {
	h := &trafficHistory{path: filepath.Join(t.TempDir(), "history.db")}
	defer h.close()
	ctx := t.Context()
	const month = 30 * 24 * time.Hour
	now := time.Now().Truncate(30*time.Minute).UnixMilli() + 12000
	cutoff := now - month.Milliseconds()
	points := []trafficPoint{
		{cutoff, 1, 2},
		{cutoff + 30*60000, 3, 4},
		{now - 3*60000, 0, 0},
		{now, 9, 5},
	}
	for _, p := range points {
		if err := h.record(ctx, p.Time, &p); err != nil {
			t.Fatal(err)
		}
	}
	h.close()
	got, err := h.summary(ctx, now, month, 30*time.Minute)
	if err != nil || !slices.Equal(got, points[1:]) {
		t.Fatalf("30-day boundary or gaps: %+v, %v", got, err)
	}
	got, err = h.summary(ctx, now, 24*time.Hour, time.Minute)
	if err != nil || !slices.Equal(got, points[2:]) {
		t.Fatalf("24-hour boundary or missing minutes: %+v, %v", got, err)
	}
	if err := h.record(ctx, now+30*60000, nil); err != nil {
		t.Fatal(err)
	}
	db, err := h.open()
	if err != nil {
		t.Fatal(err)
	}
	var count int
	if err := db.QueryRow("SELECT count(*) FROM traffic_minutes").Scan(&count); err != nil || count != 2 {
		t.Fatalf("expired minutes remain after outage: %d, %v", count, err)
	}
}

func TestTrafficSummaryAPI(t *testing.T) {
	h := &trafficHistory{path: filepath.Join(t.TempDir(), "history.db")}
	defer h.close()
	start := time.Now().Truncate(30 * time.Minute).Add(-time.Hour).UnixMilli()
	first := trafficPoint{start + 6000, 2, 1}
	second := trafficPoint{start + 66000, 4, 3}
	for _, p := range []trafficPoint{first, second} {
		if err := h.record(t.Context(), p.Time, &p); err != nil {
			t.Fatal(err)
		}
	}
	for _, tc := range []struct {
		minutes string
		step    int64
		want    []trafficPoint
	}{
		{"1440", 60000, []trafficPoint{first, second}},
		{"10080", 600000, []trafficPoint{{second.Time, 3, 2}}},
		{"43200", 1800000, []trafficPoint{{second.Time, 3, 2}}},
	} {
		w := httptest.NewRecorder()
		h.handle(w, httptest.NewRequest("GET", "/api/v1/traffic?minutes="+tc.minutes, nil))
		var result struct {
			StepMs int64
			Points []trafficPoint
		}
		if w.Code != 200 || json.Unmarshal(w.Body.Bytes(), &result) != nil || result.StepMs != tc.step || !slices.Equal(result.Points, tc.want) {
			t.Errorf("minutes=%s returned %d %s", tc.minutes, w.Code, w.Body.String())
		}
	}
}
