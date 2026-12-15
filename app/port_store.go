package main

import (
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
)

const legacyVPNPort = 55424

const vpnPortSchema = `CREATE TABLE IF NOT EXISTS vpn_port (
	id INTEGER PRIMARY KEY CHECK(id=1),
	port INTEGER NOT NULL CHECK(typeof(port)='integer' AND port BETWEEN 1 AND 65535 AND port<>1053)
)`

func validStoredVPNPort(port int) bool {
	return port >= 1 && port <= 65535 && port != 1053
}

func saveVPNPort(tx *sql.Tx, port int) error {
	if !validStoredVPNPort(port) {
		return fmt.Errorf("invalid AWG_PORT %d", port)
	}
	_, err := tx.Exec(`INSERT INTO vpn_port(id,port) VALUES(1,?)
		ON CONFLICT(id) DO UPDATE SET port=excluded.port WHERE port<>excluded.port`, port)
	return err
}

func (s *store) selectPort(configured int, choose func() (int, error)) (int, error) {
	if configured < 0 {
		return 0, fmt.Errorf("invalid AWG_PORT %d", configured)
	}
	tx, err := s.db.Begin()
	if err != nil {
		return 0, err
	}
	defer tx.Rollback()
	initialized, err := hasPortTable(tx, "vpn_port")
	if err != nil {
		return 0, err
	}
	if !initialized {
		if _, err = tx.Exec(vpnPortSchema); err != nil {
			return 0, err
		}
	}
	port := configured
	if port == 0 {
		port, err = selectAutomaticPort(tx, !initialized, choose)
		if err != nil {
			return 0, err
		}
	}
	if err = saveVPNPort(tx, port); err != nil {
		return 0, err
	}
	if err = tx.Commit(); err != nil {
		return 0, err
	}
	return port, nil
}

func selectAutomaticPort(tx *sql.Tx, legacy bool, choose func() (int, error)) (int, error) {
	var id, port int
	var kind string
	err := tx.QueryRow("SELECT id,port,typeof(port) FROM vpn_port ORDER BY id LIMIT 1").Scan(&id, &port, &kind)
	if err == nil {
		if id != 1 || kind != "integer" || !validStoredVPNPort(port) {
			return 0, errors.New("corrupt saved AWG_PORT")
		}
		return port, nil
	}
	if !errors.Is(err, sql.ErrNoRows) {
		return 0, fmt.Errorf("read saved AWG_PORT: %w", err)
	}
	if legacy {
		return legacyRestoredPort(tx)
	}
	if choose == nil {
		return 0, errors.New("automatic AWG_PORT selection is unavailable")
	}
	port, err = choose()
	if err != nil {
		return 0, err
	}
	if port < 30000 || port > 49999 {
		return 0, fmt.Errorf("automatic AWG_PORT %d is outside 30000–49999", port)
	}
	return port, nil
}

func hasPortTable(tx *sql.Tx, name string) (bool, error) {
	var exists bool
	err := tx.QueryRow("SELECT EXISTS(SELECT 1 FROM sqlite_schema WHERE type='table' AND name=?)", name).Scan(&exists)
	return exists, err
}

func legacyRestoredPort(tx *sql.Tx) (int, error) {
	hasRestoredServer, err := hasPortTable(tx, "restored_server")
	if err != nil {
		return 0, err
	}
	if !hasRestoredServer {
		return legacyVPNPort, nil
	}
	var raw string
	err = tx.QueryRow("SELECT data FROM restored_server WHERE id=1").Scan(&raw)
	if errors.Is(err, sql.ErrNoRows) {
		return legacyVPNPort, nil
	}
	if err != nil {
		return 0, err
	}
	var override serverOverride
	if json.Unmarshal([]byte(raw), &override) != nil || !validStoredVPNPort(override.Server.Config.Port) {
		return 0, errors.New("corrupt AWG_PORT in restored server settings")
	}
	return override.Server.Config.Port, nil
}
