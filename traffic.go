package main

import (
	"context"
	"database/sql"
	"encoding/json"
	"log"
	"net/http"
	"net/url"
	"os"
	"strconv"
	"sync"
	"time"
)

const (
	trafficInterval = 6 * time.Second
	trafficWindow   = 12 * time.Hour
)

type trafficPoint struct {
	Time int64   `json:"time"`
	RX   float64 `json:"rx"`
	TX   float64 `json:"tx"`
}

// Client IDs and byte counters live only in the collector's current baseline.
type trafficCounters struct{ rx, tx uint64 }
type trafficSample struct {
	at      time.Time
	uptime  int64
	clients map[string]trafficCounters
}

func readTraffic(ctx context.Context, client *http.Client) trafficSample {
	ctx, cancel := context.WithTimeout(ctx, 3*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, "http://local/api/v1/status", nil)
	if err != nil {
		return trafficSample{}
	}
	resp, err := client.Do(req)
	if err != nil {
		return trafficSample{}
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return trafficSample{}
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
	if json.NewDecoder(resp.Body).Decode(&status) != nil || !status.Healthy || status.Uptime == nil || *status.Uptime < 0 {
		return trafficSample{}
	}
	s := trafficSample{time.Now(), *status.Uptime, make(map[string]trafficCounters, len(status.Clients))}
	for _, p := range status.Clients {
		if !p.Enabled {
			continue
		}
		if _, duplicate := s.clients[p.ID]; duplicate || p.ID == "" || p.RX == nil || p.TX == nil {
			return trafficSample{}
		}
		s.clients[p.ID] = trafficCounters{*p.RX, *p.TX}
	}
	return s
}

func (s trafficSample) delta(next trafficSample) *trafficPoint {
	elapsed := next.at.Sub(s.at)
	if elapsed <= 0 || elapsed > 3*trafficInterval || next.at.UnixMilli() <= s.at.UnixMilli() || next.uptime <= s.uptime {
		return nil
	}
	// A partial sum after a reset or membership change would understate traffic.
	if s.clients == nil || next.clients == nil || len(s.clients) != len(next.clients) {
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
	scale := elapsed.Seconds() * 1_000_000
	return &trafficPoint{next.at.UnixMilli(), rx * 8 / scale, tx * 8 / scale}
}

type trafficHistory struct {
	path string
	mu   sync.Mutex
	db   *sql.DB
}

// Lazy initialization lets web start and retry even if the volume is temporarily unavailable.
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
	if _, err := db.Exec("CREATE TABLE IF NOT EXISTS traffic(time INTEGER PRIMARY KEY, rx REAL NOT NULL, tx REAL NOT NULL)"); err != nil {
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
	if p != nil {
		if _, err = tx.ExecContext(ctx, "INSERT OR REPLACE INTO traffic(time,rx,tx) VALUES(?,?,?)", p.Time, p.RX, p.TX); err != nil {
			return err
		}
	}
	return tx.Commit()
}

func (h *trafficHistory) collect(ctx context.Context, client *http.Client) {
	ticker := time.NewTicker(trafficInterval)
	defer ticker.Stop()
	defer h.close()
	defer client.CloseIdleConnections()
	var previous trafficSample
	var failed bool
	for {
		next := readTraffic(ctx, client)
		// Prune the rolling window even when the agent is down. An invalid
		// sample also clears the baseline so recovery cannot bridge the gap.
		err := h.record(ctx, time.Now().UnixMilli(), previous.delta(next))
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
	db, err := h.open()
	if err != nil {
		return nil, err
	}
	start := max(now-trafficWindow.Milliseconds(), since)
	rows, err := db.QueryContext(ctx, "SELECT time,rx,tx FROM traffic WHERE time > ? AND time <= ? ORDER BY time", start, now)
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
	if err != nil || since < 0 || len(q["since"]) > 1 {
		failure(w, 400, "Некорректное время начала выборки")
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 3*time.Second)
	defer cancel()
	now := time.Now().UnixMilli()
	points, err := h.points(ctx, now, since)
	if err != nil {
		failure(w, 503, "История трафика временно недоступна")
		return
	}
	respond(w, 200, object{"now": now, "points": points})
}
