package main

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"slices"
	"time"
)

// A nil map means no trustworthy roster. A zero timestamp keeps an existing
// client's history without manufacturing a sample during a gap or disable.
type clientRates map[[sha256.Size]byte]trafficPoint

func (rates clientRates) archive(ctx context.Context, tx *sql.Tx, now int64) error {
	// Separate range seeks avoid scanning the whole expiry index on each poll.
	cutoff := now - trafficWindow.Milliseconds()
	if _, err := tx.ExecContext(ctx, "DELETE FROM client_traffic WHERE time <= ?", cutoff); err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, "DELETE FROM client_traffic WHERE time > ?", now); err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, `DELETE FROM client_traffic_minutes WHERE minute <= ?1/60000 AND time <= ?1`,
		now-trafficArchive.Milliseconds()); err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, `DELETE FROM client_traffic_minutes WHERE minute >= ?1/60000 AND time > ?1`,
		now); err != nil || rates == nil {
		return err
	}
	raw, err := tx.PrepareContext(ctx, `INSERT INTO client_traffic(client,time,rx,tx)
		VALUES(?,?,?,?) ON CONFLICT(client,time) DO NOTHING`)
	if err != nil {
		return err
	}
	defer raw.Close()
	// Samples arrive in time order. Reopening or replaying the latest sample
	// cannot add it a second time, even partway through a minute.
	st, err := tx.PrepareContext(ctx, `INSERT INTO client_traffic_minutes(client,minute,time,rx_sum,tx_sum,samples)
		VALUES(?1,?2/60000,?2,?3,?4,1)
		ON CONFLICT(client,minute) DO UPDATE SET time=excluded.time,
			rx_sum=rx_sum+excluded.rx_sum, tx_sum=tx_sum+excluded.tx_sum, samples=samples+1
		WHERE excluded.time>client_traffic_minutes.time`)
	if err != nil {
		return err
	}
	defer st.Close()
	for key, p := range rates {
		if p.Time == 0 || p.Time > now || p.Time <= now-trafficArchive.Milliseconds() {
			continue
		}
		if p.Time > cutoff {
			if _, err := raw.ExecContext(ctx, key[:], p.Time, p.RX, p.TX); err != nil {
				return err
			}
		}
		if _, err := st.ExecContext(ctx, key[:], p.Time, p.RX, p.TX); err != nil {
			return err
		}
	}
	return rates.prune(ctx, tx)
}

func (rates clientRates) prune(ctx context.Context, tx *sql.Tx) error {
	// Seek to each next distinct key in the primary index. A DISTINCT scan
	// would read up to 43,200 minute rows per client every six seconds.
	rows, err := tx.QueryContext(ctx, `WITH RECURSIVE known(id) AS (
		SELECT MIN(client) FROM client_traffic_minutes
		UNION ALL
		SELECT (SELECT MIN(client) FROM client_traffic_minutes WHERE client > known.id)
		FROM known WHERE id IS NOT NULL
	), clients(id) AS (
		SELECT id FROM known WHERE id IS NOT NULL
		UNION SELECT client FROM client_traffic_counts
	) SELECT id, COALESCE(n,0) FROM clients LEFT JOIN client_traffic_counts ON client=id`)
	if err != nil {
		return err
	}
	defer rows.Close()
	limit := clientPointLimit(len(rates))
	var removed [][]byte
	type excessPoints struct {
		key []byte
		n   int
	}
	var overflow []excessPoints
	for rows.Next() {
		var key []byte
		var count int
		if err := rows.Scan(&key, &count); err != nil {
			return err
		}
		if len(key) == sha256.Size {
			if _, present := rates[[sha256.Size]byte(key)]; !present {
				removed = append(removed, key)
			} else if count > limit {
				overflow = append(overflow, excessPoints{key, count - limit})
			}
		}
	}
	if err := rows.Err(); err != nil {
		return err
	}
	for _, key := range removed {
		if _, err := tx.ExecContext(ctx, "DELETE FROM client_traffic WHERE client=?", key); err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, "DELETE FROM client_traffic_minutes WHERE client=?", key); err != nil {
			return err
		}
	}
	// Seek from the oldest point. In steady state at most one row overflows
	// per client, including when the six-second ticker runs slightly early.
	for _, excess := range overflow {
		if _, err := tx.ExecContext(ctx, `DELETE FROM client_traffic WHERE client=?1 AND time<=(
			SELECT time FROM client_traffic WHERE client=?1 ORDER BY time LIMIT 1 OFFSET ?2
		)`, excess.key, excess.n-1); err != nil {
			return err
		}
	}
	return nil
}

func (h *trafficHistory) clientPoints(ctx context.Context, id string, now, since int64) []trafficPoint {
	live, end, limit := h.clients.recent(id, now, since)
	start := max(now-trafficWindow.Milliseconds(), since)
	if h.path == "" || end <= start || len(live) >= limit {
		return live
	}
	// Read only the prefix preceding the in-memory ring. A failed write
	// must not hide newer measurements, even once the archive recovers.
	key := sha256.Sum256([]byte(id))
	stored, err := h.query(ctx, `SELECT time,rx,tx FROM client_traffic
		WHERE client=? AND time>? AND time<=? ORDER BY time DESC LIMIT ?`,
		key[:], start, end, limit-len(live))
	if err != nil || len(stored) == 0 {
		return live
	}
	slices.Reverse(stored)
	return append(stored, live...)
}

func (h *trafficHistory) clientSummary(ctx context.Context, id string, now int64, window, step time.Duration) ([]trafficPoint, error) {
	key := sha256.Sum256([]byte(id))
	return h.query(ctx, `SELECT MAX(time), SUM(rx_sum)/SUM(samples), SUM(tx_sum)/SUM(samples)
		FROM client_traffic_minutes WHERE client=?1 AND minute BETWEEN ?2/60000 AND ?3/60000 AND time > ?2 AND time <= ?3
		GROUP BY minute/?4 ORDER BY minute/?4`, key[:], now-window.Milliseconds(), now, int64(step/time.Minute))
}
