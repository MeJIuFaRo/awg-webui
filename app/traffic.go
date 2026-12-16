package main

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"log"
	"net/http"
	"net/url"
	"os"
	"strconv"
	"sync"
	"syscall"
	"time"
)

const (
	trafficInterval = 6 * time.Second
	trafficWindow   = 12 * time.Hour
	trafficArchive  = 30 * 24 * time.Hour
)

type trafficPoint struct {
	Time int64   `json:"time"`
	RX   float64 `json:"rx"`
	TX   float64 `json:"tx"`
}

// Raw client IDs and byte counters stay in memory.
type trafficCounters struct{ rx, tx uint64 }
type trafficSample struct {
	at      time.Time
	uptime  int64
	clients map[string]trafficCounters
}

type trafficSnapshot struct {
	trafficSample
	disabled map[string]bool
}

func readTraffic(ctx context.Context, client *http.Client) trafficSnapshot {
	ctx, cancel := context.WithTimeout(ctx, 3*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, "http://local"+metricsPath, nil)
	if err != nil {
		return trafficSnapshot{}
	}
	resp, err := client.Do(req)
	if err != nil {
		return trafficSnapshot{}
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return trafficSnapshot{}
	}
	var status struct {
		Healthy bool
		Uptime  *int64
		Clients []struct {
			ID      string
			Enabled bool
			RX, TX  *uint64
		}
	}
	if json.NewDecoder(resp.Body).Decode(&status) != nil || !status.Healthy || status.Uptime == nil || *status.Uptime < 0 || status.Clients == nil {
		return trafficSnapshot{}
	}
	s := trafficSnapshot{
		trafficSample: trafficSample{time.Now(), *status.Uptime, make(map[string]trafficCounters, len(status.Clients))},
		disabled:      map[string]bool{},
	}
	for _, p := range status.Clients {
		if _, duplicate := s.clients[p.ID]; duplicate || s.disabled[p.ID] || p.ID == "" {
			return trafficSnapshot{}
		}
		if !p.Enabled {
			s.disabled[p.ID] = true
			continue
		}
		if p.RX == nil || p.TX == nil {
			return trafficSnapshot{}
		}
		s.clients[p.ID] = trafficCounters{*p.RX, *p.TX}
	}
	return s
}

func (s trafficSample) scale(next trafficSample) float64 {
	elapsed := next.at.Sub(s.at)
	if s.clients == nil || next.clients == nil || elapsed <= 0 || elapsed > 3*trafficInterval || next.at.UnixMilli() <= s.at.UnixMilli() || next.uptime <= s.uptime {
		return 0
	}
	return elapsed.Seconds() * 1_000_000
}

func (s trafficSample) delta(next trafficSample) *trafficPoint {
	// A partial sum after a reset or membership change would understate traffic.
	scale := s.scale(next)
	if scale == 0 || len(s.clients) != len(next.clients) {
		return nil
	}
	var rx, tx float64
	for id, before := range s.clients {
		after, ok := next.clients[id]
		if !ok || after.rx < before.rx || after.tx < before.tx {
			return nil
		}
		rx += float64(after.rx - before.rx)
		tx += float64(after.tx - before.tx)
	}
	return &trafficPoint{next.at.UnixMilli(), rx * 8 / scale, tx * 8 / scale}
}

type trafficHistory struct {
	path    string
	mu      sync.Mutex
	db      *sql.DB
	clients clientTraffic
}

// Lazy initialization lets the journal start and retry even if the volume is temporarily unavailable.
func (h *trafficHistory) open() (*sql.DB, error) {
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.db != nil {
		return h.db, nil
	}
	f, err := os.OpenFile(h.path, os.O_CREATE|os.O_RDWR, 0600)
	if err != nil {
		return nil, err
	}
	if err := f.Close(); err != nil {
		return nil, err
	}
	db, err := sql.Open("sqlite3", h.path+"?_busy_timeout=1000&_journal_mode=WAL&_synchronous=NORMAL")
	if err != nil {
		return nil, err
	}
	db.SetMaxOpenConns(1)
	// Backfill the existing 12-hour history in one atomic statement. A restart
	// must never replace complete minutes with partially expired raw data.
	if _, err := db.Exec(`
		PRAGMA temp_store=MEMORY;
		CREATE TABLE IF NOT EXISTS traffic(time INTEGER PRIMARY KEY, rx REAL NOT NULL, tx REAL NOT NULL);
		CREATE TABLE IF NOT EXISTS traffic_minutes(
			minute INTEGER PRIMARY KEY, time INTEGER NOT NULL,
			rx_sum REAL NOT NULL, tx_sum REAL NOT NULL, samples INTEGER NOT NULL
		);
		CREATE TABLE IF NOT EXISTS client_traffic_minutes(
			client BLOB NOT NULL, minute INTEGER NOT NULL, time INTEGER NOT NULL,
			rx_sum REAL NOT NULL, tx_sum REAL NOT NULL, samples INTEGER NOT NULL,
			PRIMARY KEY(client,minute)
		) WITHOUT ROWID;
		CREATE INDEX IF NOT EXISTS client_traffic_expiry ON client_traffic_minutes(minute,time);
		CREATE TABLE IF NOT EXISTS client_traffic(
			client BLOB NOT NULL, time INTEGER NOT NULL, rx REAL NOT NULL, tx REAL NOT NULL,
			PRIMARY KEY(client,time)
		) WITHOUT ROWID;
		CREATE INDEX IF NOT EXISTS client_traffic_time ON client_traffic(time);
		-- Seed once from any imported measurements. Keep counts in the same
		-- transaction so the rolling budget never requires a full table scan.
		CREATE TABLE IF NOT EXISTS client_traffic_counts AS
			SELECT client, COUNT(*) AS n FROM client_traffic GROUP BY client;
		CREATE UNIQUE INDEX IF NOT EXISTS client_traffic_counts_client ON client_traffic_counts(client);
		CREATE TRIGGER IF NOT EXISTS client_traffic_insert AFTER INSERT ON client_traffic BEGIN
			INSERT INTO client_traffic_counts(client,n) VALUES(NEW.client,1)
			ON CONFLICT(client) DO UPDATE SET n=n+1;
		END;
		CREATE TRIGGER IF NOT EXISTS client_traffic_delete AFTER DELETE ON client_traffic BEGIN
			UPDATE client_traffic_counts SET n=n-1 WHERE client=OLD.client;
			DELETE FROM client_traffic_counts WHERE client=OLD.client AND n=0;
		END;
		INSERT INTO traffic_minutes(minute,time,rx_sum,tx_sum,samples)
		SELECT time/60000, MAX(time), SUM(rx), SUM(tx), COUNT(*)
		FROM traffic WHERE NOT EXISTS (SELECT 1 FROM traffic_minutes)
		GROUP BY time/60000;`); err != nil {
		db.Close()
		return nil, err
	}
	h.db = db
	return db, nil
}

func (h *trafficHistory) close() {
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.db != nil {
		h.db.Close()
		h.db = nil
	}
}

func (h *trafficHistory) record(ctx context.Context, now int64, p *trafficPoint) error {
	return h.recordBatch(ctx, now, p, nil)
}

func (h *trafficHistory) recordBatch(ctx context.Context, now int64, p *trafficPoint, rates clientRates) error {
	db, err := h.open()
	if err != nil {
		return err
	}
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if _, err = tx.ExecContext(ctx, "DELETE FROM traffic WHERE time <= ? OR time > ?", now-trafficWindow.Milliseconds(), now); err != nil {
		return err
	}
	// The minute key bounds the index scan. Use the actual last observation
	// for expiration, including a partial minute at either edge.
	if _, err = tx.ExecContext(ctx, `DELETE FROM traffic_minutes
		WHERE (minute <= ?1/60000 AND time <= ?1) OR (minute >= ?2/60000 AND time > ?2)`,
		now-trafficArchive.Milliseconds(), now); err != nil {
		return err
	}
	if p != nil {
		if _, err = tx.ExecContext(ctx, "INSERT OR REPLACE INTO traffic(time,rx,tx) VALUES(?,?,?)", p.Time, p.RX, p.TX); err != nil {
			return err
		}
		// Recompute just this minute (normally ten rows). Replaying a write or
		// restarting mid-minute cannot count the same timestamp twice.
		if _, err = tx.ExecContext(ctx, `INSERT OR REPLACE INTO traffic_minutes(minute,time,rx_sum,tx_sum,samples)
			SELECT ?1, MAX(time), SUM(rx), SUM(tx), COUNT(*)
			FROM traffic WHERE time >= ?1*60000 AND time < (?1+1)*60000`, p.Time/60000); err != nil {
			return err
		}
	}
	if err := rates.archive(ctx, tx, now); err != nil {
		return err
	}
	return tx.Commit()
}

func (h *trafficHistory) collectSample(ctx context.Context, client *http.Client, restoreDir string, previous trafficSample) (trafficSample, error) {
	guard, err := tryRestoreLock(restoreDir, syscall.LOCK_SH)
	if errors.Is(err, syscall.EWOULDBLOCK) {
		return trafficSample{}, nil
	}
	if err != nil {
		return trafficSample{}, err
	}
	defer guard.Close()
	if restoreInProgress(restoreDir) {
		return trafficSample{}, nil
	}
	next := readTraffic(ctx, client)
	// Prune the rolling window even when the agent is down. An invalid
	// sample clears the baseline so recovery cannot bridge the gap.
	now := time.Now().UnixMilli()
	rates := h.clients.record(now, previous, next)
	return next.trafficSample, h.recordBatch(ctx, now, previous.delta(next.trafficSample), rates)
}

func (h *trafficHistory) collect(ctx context.Context, client *http.Client, restoreDir string) {
	ticker := time.NewTicker(trafficInterval)
	defer ticker.Stop()
	defer h.close()
	defer client.CloseIdleConnections()
	var previous trafficSample
	var failed bool
	for {
		next, err := h.collectSample(ctx, client, restoreDir, previous)
		previous = next
		if err != nil {
			h.close()
			if !failed {
				log.Printf("traffic history unavailable: %v", err)
			}
		} else if failed {
			log.Print("traffic history available")
		}
		failed = err != nil
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
		}
	}
}

func (h *trafficHistory) points(ctx context.Context, now, since int64) ([]trafficPoint, error) {
	start := max(now-trafficWindow.Milliseconds(), since)
	return h.query(ctx, "SELECT time,rx,tx FROM traffic WHERE time > ? AND time <= ? ORDER BY time", start, now)
}

func (h *trafficHistory) summary(ctx context.Context, now int64, window, step time.Duration) ([]trafficPoint, error) {
	// Weight by actual sample counts. Empty buckets stay absent and partial
	// buckets end at the last observation, never at an invented future time.
	return h.query(ctx, `SELECT MAX(time), SUM(rx_sum)/SUM(samples), SUM(tx_sum)/SUM(samples)
		FROM traffic_minutes WHERE minute BETWEEN ?1/60000 AND ?2/60000 AND time > ?1 AND time <= ?2
		GROUP BY minute/?3 ORDER BY minute/?3`, now-window.Milliseconds(), now, int64(step/time.Minute))
}

func (h *trafficHistory) query(ctx context.Context, query string, args ...any) ([]trafficPoint, error) {
	db, err := h.open()
	if err != nil {
		return nil, err
	}
	rows, err := db.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	points := []trafficPoint{}
	for rows.Next() {
		var p trafficPoint
		if err := rows.Scan(&p.Time, &p.RX, &p.TX); err != nil {
			return nil, err
		}
		points = append(points, p)
	}
	return points, rows.Err()
}

func (h *trafficHistory) handle(w http.ResponseWriter, r *http.Request) {
	q, err := url.ParseQuery(r.URL.RawQuery)
	var since int64
	if err == nil && q.Has("since") {
		since, err = strconv.ParseInt(q.Get("since"), 10, 64)
	}
	if err != nil || since < 0 || len(q["since"]) > 1 || len(q["minutes"]) > 1 || (q.Has("since") && q.Has("minutes")) {
		failure(w, 400, "Некорректное время начала выборки")
		return
	}
	now := time.Now().UnixMilli()
	id := q.Get("client")
	if q.Has("client") && (len(q["client"]) != 1 || id == "") {
		failure(w, 400, "Некорректный запрос истории клиента")
		return
	}
	window, step := trafficWindow, trafficInterval
	if q.Has("minutes") {
		switch q.Get("minutes") {
		case "1440":
			window, step = 24*time.Hour, time.Minute
		case "10080":
			window, step = 7*24*time.Hour, 10*time.Minute
		case "43200":
			window, step = trafficArchive, 30*time.Minute
		default:
			failure(w, 400, "Некорректный период истории трафика")
			return
		}
	}
	ctx, cancel := context.WithTimeout(r.Context(), 3*time.Second)
	defer cancel()
	var points []trafficPoint
	switch {
	case id != "" && q.Has("minutes"):
		points, err = h.clientSummary(ctx, id, now, window, step)
	case id != "":
		points = h.clientPoints(ctx, id, now, since)
	case q.Has("minutes"):
		points, err = h.summary(ctx, now, window, step)
	default:
		points, err = h.points(ctx, now, since)
	}
	if err != nil {
		failure(w, 503, "История трафика временно недоступна")
		return
	}
	result := object{"now": now, "stepMs": step.Milliseconds(), "points": points}
	if id != "" {
		result["client"] = id
	}
	respond(w, 200, result)
}
