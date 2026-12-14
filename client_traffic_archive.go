package main

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"time"
)

// A nil map means no trustworthy roster. A zero timestamp keeps an existing
// client's history without manufacturing a sample during a gap or disable.
type clientRates map[[sha256.Size]byte]trafficPoint

func (rates clientRates) archive(ctx context.Context, tx *sql.Tx, now int64) error {
	// Separate range seeks avoid scanning the whole expiry index on each poll.
	if _, err := tx.ExecContext(ctx, `DELETE FROM client_traffic_minutes WHERE minute <= ?1/60000 AND time <= ?1`,
		now-trafficArchive.Milliseconds()); err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, `DELETE FROM client_traffic_minutes WHERE minute >= ?1/60000 AND time > ?1`,
		now); err != nil || rates == nil {
		return err
	}
	if err := rates.removeDeleted(ctx, tx); err != nil {
		return err
	}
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
		if p.Time != 0 {
			if _, err := st.ExecContext(ctx, key[:], p.Time, p.RX, p.TX); err != nil {
				return err
			}
		}
	}
	return nil
}

func (rates clientRates) removeDeleted(ctx context.Context, tx *sql.Tx) error {
	// Seek to each next distinct key in the primary index. A DISTINCT scan
	// would read up to 43,200 minute rows per client every six seconds.
	rows, err := tx.QueryContext(ctx, `WITH RECURSIVE known(id) AS (
		SELECT MIN(client) FROM client_traffic_minutes
		UNION ALL
		SELECT (SELECT MIN(client) FROM client_traffic_minutes WHERE client > known.id)
		FROM known WHERE id IS NOT NULL
	) SELECT id FROM known WHERE id IS NOT NULL`)
	if err != nil {
		return err
	}
	defer rows.Close()
	var removed [][]byte
	for rows.Next() {
		var key []byte
		if err := rows.Scan(&key); err != nil {
			return err
		}
		if len(key) == sha256.Size {
			if _, present := rates[[sha256.Size]byte(key)]; !present {
				removed = append(removed, key)
			}
		}
	}
	if err := rows.Err(); err != nil {
		return err
	}
	for _, key := range removed {
		if _, err := tx.ExecContext(ctx, "DELETE FROM client_traffic_minutes WHERE client=?", key); err != nil {
			return err
		}
	}
	return nil
}

func (h *trafficHistory) clientSummary(ctx context.Context, id string, now int64, window, step time.Duration) ([]trafficPoint, error) {
	key := sha256.Sum256([]byte(id))
	return h.query(ctx, `SELECT MAX(time), SUM(rx_sum)/SUM(samples), SUM(tx_sum)/SUM(samples)
		FROM client_traffic_minutes WHERE client=?1 AND minute BETWEEN ?2/60000 AND ?3/60000 AND time > ?2 AND time <= ?3
		GROUP BY minute/?4 ORDER BY minute/?4`, key[:], now-window.Milliseconds(), now, int64(step/time.Minute))
}
