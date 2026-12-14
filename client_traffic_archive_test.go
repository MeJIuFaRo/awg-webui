package main

import (
	"bytes"
	"crypto/sha256"
	"encoding/json"
	"net/http/httptest"
	"path/filepath"
	"slices"
	"testing"
	"time"
)

func TestClientTrafficArchive(t *testing.T) {
	h := &trafficHistory{path: filepath.Join(t.TempDir(), "history.db")}
	defer h.close()
	ctx := t.Context()
	start := time.Now().Truncate(30 * time.Minute).Add(-time.Hour).UnixMilli()
	a, b := sha256.Sum256([]byte("alice")), sha256.Sum256([]byte("bob"))
	first, second := trafficPoint{start + 6000, 3, 0}, trafficPoint{start + 12000, 9, 6}
	idle := trafficPoint{start + 66000, 0, 0}
	other := trafficPoint{first.Time, 99, 99}
	for _, p := range []trafficPoint{first, second, second, idle} {
		if err := h.recordBatch(ctx, p.Time, &other, clientRates{a: p, b: other}); err != nil {
			t.Fatal(err)
		}
		h.close() // reopen even in the middle of the same minute
	}
	for _, tc := range []struct {
		id, minutes string
		step        int64
		want        []trafficPoint
	}{
		{"alice", "1440", 60000, []trafficPoint{{second.Time, 6, 3}, idle}},
		{"alice", "10080", 600000, []trafficPoint{{idle.Time, 4, 2}}},
		{"alice", "43200", 1800000, []trafficPoint{{idle.Time, 4, 2}}},
		{"bob", "1440", 60000, []trafficPoint{other}},
		{"unknown", "1440", 60000, []trafficPoint{}},
	} {
		w := httptest.NewRecorder()
		h.handle(w, httptest.NewRequest("GET", "/api/v1/traffic?client="+tc.id+"&minutes="+tc.minutes, nil))
		var got struct {
			Client      string
			Now, StepMs int64
			Points      []trafficPoint
		}
		if w.Code != 200 || json.Unmarshal(w.Body.Bytes(), &got) != nil || got.Client != tc.id || got.Now < idle.Time ||
			got.StepMs != tc.step || got.Points == nil || !slices.Equal(got.Points, tc.want) {
			t.Errorf("%s/%s returned %d %s", tc.id, tc.minutes, w.Code, w.Body.String())
		}
	}
	db, err := h.open()
	if err != nil {
		t.Fatal(err)
	}
	var hash []byte
	var samples int
	if err = db.QueryRow(`SELECT client, samples FROM client_traffic_minutes WHERE time=?`, second.Time).Scan(&hash, &samples); err != nil || samples != 2 || !bytes.Equal(hash, a[:]) {
		t.Fatalf("digest or duplicate count: %x %d %v", hash, samples, err)
	}
}

func TestClientTrafficArchiveRetention(t *testing.T) {
	h := &trafficHistory{path: filepath.Join(t.TempDir(), "history.db")}
	defer h.close()
	start := time.Unix(1_700_000_000, 0)
	base := trafficSample{start, 10, map[string]trafficCounters{"a": {0, 0}, "b": {0, 0}}}
	next := trafficSnapshot{trafficSample{start.Add(trafficInterval), 16, base.clients}, nil}
	now := next.at.UnixMilli()
	check := func(at int64, snapshot trafficSnapshot, want int) {
		t.Helper()
		rates := h.clients.record(at, base, snapshot)
		if err := h.recordBatch(t.Context(), at, nil, rates); err != nil {
			t.Fatal(err)
		}
		db, err := h.open()
		if err != nil {
			t.Fatal(err)
		}
		var count int
		if err := db.QueryRow("SELECT COUNT(*) FROM client_traffic_minutes").Scan(&count); err != nil || count != want {
			t.Fatalf("retention: got %d rows, want %d, err=%v", count, want, err)
		}
	}
	check(now, next, 2)
	h.close()
	check(now+6000, trafficSnapshot{}, 2)
	off := trafficSnapshot{trafficSample{start.Add(18 * time.Second), 28, map[string]trafficCounters{}}, map[string]bool{"a": true}}
	check(now+12000, off, 1)
	points, err := h.clientSummary(t.Context(), "a", now+12000, trafficArchive, time.Minute)
	if err != nil || !slices.Equal(points, []trafficPoint{{Time: now}}) {
		t.Fatalf("disabled client lost history: %+v %v", points, err)
	}
	check(now+trafficArchive.Milliseconds(), trafficSnapshot{}, 0)
}
