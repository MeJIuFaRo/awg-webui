package main

import (
	"crypto/sha256"
	"database/sql"
	"encoding/json"
	"net/http/httptest"
	"path/filepath"
	"slices"
	"strconv"
	"testing"
	"time"
)

func TestClientTrafficRestart(t *testing.T) {
	ctx := t.Context()
	path := filepath.Join(t.TempDir(), "history.db")
	start := time.Now().Add(-time.Minute).Truncate(time.Second)
	key := sha256.Sum256([]byte("alice"))
	first := trafficPoint{start.UnixMilli(), 3, 5}
	old := &trafficHistory{path: path}
	if err := old.recordBatch(ctx, first.Time, nil, clientRates{key: first}); err != nil {
		t.Fatal(err)
	}
	old.close()

	h := &trafficHistory{path: path}
	defer h.close()
	check := func(since int64, want ...trafficPoint) {
		t.Helper()
		w := httptest.NewRecorder()
		q := "/api/v1/traffic?client=alice&since=" + strconv.FormatInt(since, 10)
		h.handle(w, httptest.NewRequest("GET", q, nil))
		var got struct {
			Points []trafficPoint
			StepMs int64
		}
		if w.Code != 200 || json.Unmarshal(w.Body.Bytes(), &got) != nil || got.StepMs != 6000 ||
			got.Points == nil || !slices.Equal(got.Points, want) {
			t.Fatalf("since %d: %d %s, want %+v", since, w.Code, w.Body.String(), want)
		}
	}
	check(0, first)
	var previous trafficSample
	poll := func(i int64, rx uint64) error {
		at := start.Add(time.Duration(i) * trafficInterval)
		next := trafficSnapshot{trafficSample{at, i * 6, map[string]trafficCounters{"alice": {rx, 0}}}, nil}
		rates := h.clients.record(at.UnixMilli(), previous, next)
		previous = next.trafficSample
		return h.recordBatch(ctx, at.UnixMilli(), nil, rates)
	}
	if err := poll(1, 0); err != nil {
		t.Fatal(err)
	}
	check(0, first) // The first poll after a restart is only a baseline.
	db, err := h.open()
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`CREATE TRIGGER unavailable BEFORE INSERT ON client_traffic_minutes
		BEGIN SELECT RAISE(ABORT, 'unavailable'); END`); err != nil {
		t.Fatal(err)
	}
	second := trafficPoint{first.Time + 12000, 1, 0}
	if err := poll(2, 750000); err == nil {
		t.Fatal("expected an archive failure")
	}
	var n int
	if err := db.QueryRow("SELECT n FROM client_traffic_counts WHERE client=?", key[:]).Scan(&n); err != nil || n != 1 {
		t.Fatalf("failed transaction leaked a point: %d %v", n, err)
	}
	check(0, first, second)
	if _, err := db.Exec("DROP TRIGGER unavailable"); err != nil {
		t.Fatal(err)
	}
	third := trafficPoint{Time: first.Time + 18000}
	if err := poll(3, 750000); err != nil {
		t.Fatal(err)
	}
	check(0, first, second, third)
	check(first.Time, second, third)
	check(second.Time, third)
	check(third.Time)
}

func TestClientTrafficImportedBudget(t *testing.T) {
	ctx := t.Context()
	path := filepath.Join(t.TempDir(), "history.db")
	db, err := sql.Open("sqlite3", path)
	if err != nil {
		t.Fatal(err)
	}
	// Imported six-second samples may precede the first web startup. They
	// must be counted without creating or changing any minute summaries.
	if _, err := db.Exec(`CREATE TABLE client_traffic(
		client BLOB NOT NULL, time INTEGER NOT NULL, rx REAL NOT NULL, tx REAL NOT NULL,
		PRIMARY KEY(client,time)
	) WITHOUT ROWID`); err != nil {
		t.Fatal(err)
	}
	const peers = 256
	const limit = clientPointBudget / peers
	key := sha256.Sum256([]byte("alice"))
	if _, err := db.Exec(`WITH RECURSIVE seq(i) AS (SELECT 1 UNION ALL SELECT i+1 FROM seq WHERE i<?)
		INSERT INTO client_traffic SELECT ?,i*6000,i,0 FROM seq`, limit+2, key[:]); err != nil {
		t.Fatal(err)
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
	h := &trafficHistory{path: path}
	defer h.close()
	now := int64((limit + 2) * 6000)
	rates := clientRates{key: {}}
	for i := 1; i < peers; i++ {
		rates[sha256.Sum256([]byte(strconv.Itoa(i)))] = trafficPoint{}
	}
	record := func(at int64, roster clientRates) {
		t.Helper()
		if err := h.recordBatch(ctx, at, nil, roster); err != nil {
			t.Fatal(err)
		}
	}
	record(now, rates)
	h.close()
	got := h.clientPoints(ctx, "alice", now, 0)
	if len(got) != limit || got[0].Time != 18000 || got[limit-1].Time != now {
		t.Fatalf("unexpected retained window, %d points", len(got))
	}
	if minutes, err := h.clientSummary(ctx, "alice", now, trafficArchive, time.Minute); err != nil || len(minutes) != 0 {
		t.Fatalf("unexpected minutes: %+v %v", minutes, err)
	}
	record(now-6000, nil) // A clock rollback removes only the future point.
	record(18000+trafficWindow.Milliseconds(), nil)
	got = h.clientPoints(ctx, "alice", 18000+trafficWindow.Milliseconds(), 0)
	if len(got) != limit-2 || got[0].Time != 24000 || got[len(got)-1].Time != now-6000 {
		t.Fatalf("unexpected outage retention, %d points", len(got))
	}
	record(18000+trafficWindow.Milliseconds(), clientRates{})
	db, err = h.open()
	if err != nil {
		t.Fatal(err)
	}
	var count int
	if err := db.QueryRow("SELECT (SELECT COUNT(*) FROM client_traffic) + (SELECT COUNT(*) FROM client_traffic_counts)").Scan(&count); err != nil || count != 0 {
		t.Fatalf("deleted client retained %d records: %v", count, err)
	}
}
