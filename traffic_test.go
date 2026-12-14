package main

import (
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
			if !ok || time.Until(deadline) >= 6*time.Second || r.Method != "GET" || r.URL.Path != "/api/v1/status" {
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

func TestTrafficAPI(t *testing.T) {
	s := &webServer{}
	s.traffic.path = filepath.Join(t.TempDir(), "history.db")
	defer s.traffic.close()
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
	now := time.Now().UnixMilli()
	points := []trafficPoint{{now - 12_000, 3, 4}, {now - 6000, 0, 1}}
	for _, p := range points {
		if err := s.traffic.record(t.Context(), p.Time, &p); err != nil {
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
	} {
		r := httptest.NewRequest("GET", "/api/v1/traffic"+tc.query, nil)
		w := httptest.NewRecorder()
		s.traffic.handle(w, r)
		if tc.want == nil {
			if w.Code != 400 {
				t.Errorf("invalid %q returned %d", tc.query, w.Code)
			}
			continue
		}
		var result struct {
			Now    int64
			Points []trafficPoint
		}
		if w.Code != 200 || json.Unmarshal(w.Body.Bytes(), &result) != nil || result.Now < now || result.Now > time.Now().UnixMilli() || result.Points == nil || !slices.Equal(result.Points, tc.want) {
			t.Errorf("unexpected response for %q: %d %s", tc.query, w.Code, w.Body.String())
		}
	}
}
