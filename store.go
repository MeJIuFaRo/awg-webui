package main

import (
	"crypto/aes"
	"crypto/cipher"
	"database/sql"
	"encoding/base64"
	"encoding/json"
	"errors"
	_ "github.com/mattn/go-sqlite3"
	"net/netip"
	"strings"
	"unicode/utf8"
)

type peer struct {
	ID                   string `json:"id"`
	Name                 string `json:"name"`
	IP                   string `json:"ip"`
	Enabled              bool   `json:"enabled"`
	Filter               bool   `json:"filter"`
	Warp                 bool   `json:"warp"`
	Handshake            int64  `json:"handshake"`
	EndpointIP           string `json:"endpointIp,omitempty"`
	EndpointPublic       bool   `json:"endpointPublic,omitempty"`
	RX                   uint64 `json:"rx"`
	TX                   uint64 `json:"tx"`
	Public, Private, PSK string `json:"-"`
}

type store struct {
	db  *sql.DB
	box cipher.AEAD
}

func openStore(path, master string) (*store, error) {
	key, e := base64.StdEncoding.DecodeString(master)
	if e != nil {
		return nil, e
	}
	block, e := aes.NewCipher(key)
	if e != nil {
		return nil, e
	}
	box, e := cipher.NewGCMWithRandomNonce(block)
	if e != nil {
		return nil, e
	}
	db, e := sql.Open("sqlite3", path+"?_busy_timeout=5000&_journal_mode=WAL&_synchronous=FULL&_secure_delete=on")
	if e != nil {
		return nil, e
	}
	db.SetMaxOpenConns(1)
	_, e = db.Exec("CREATE TABLE IF NOT EXISTS clients(id TEXT PRIMARY KEY, name TEXT UNIQUE COLLATE NOCASE NOT NULL, ip TEXT UNIQUE NOT NULL, enabled INTEGER, filter INTEGER, keys BLOB NOT NULL)")
	if e != nil {
		db.Close()
		return nil, e
	}
	// A separate table keeps the previous client schema readable on rollback.
	// Existing peers have no exclusion, so new and old clients default to WARP.
	if _, e = db.Exec(`CREATE TABLE IF NOT EXISTS warp_exempt (id TEXT PRIMARY KEY);
		CREATE TABLE IF NOT EXISTS warp_settings (id INTEGER PRIMARY KEY CHECK(id=1), enabled INTEGER NOT NULL, consent INTEGER NOT NULL);
		INSERT OR IGNORE INTO warp_settings VALUES(1,0,0);
		CREATE TRIGGER IF NOT EXISTS cleanup_warp AFTER DELETE ON clients BEGIN DELETE FROM warp_exempt WHERE id=OLD.id; END;`); e != nil {
		db.Close()
		return nil, e
	}
	return &store{db, box}, nil
}

func (s *store) all() ([]peer, error) {
	rows, e := s.db.Query("SELECT id,name,ip,enabled,filter,keys,id NOT IN (SELECT id FROM warp_exempt) FROM clients ORDER BY rowid")
	if e != nil {
		return nil, e
	}
	defer rows.Close()
	list := []peer{}
	for rows.Next() {
		var p peer
		var encrypted []byte
		if e = rows.Scan(&p.ID, &p.Name, &p.IP, &p.Enabled, &p.Filter, &encrypted, &p.Warp); e != nil {
			return nil, e
		}
		raw, e := s.box.Open(nil, nil, encrypted, []byte(p.ID))
		if e != nil {
			return nil, e
		}
		var keys [3]string
		if e = json.Unmarshal(raw, &keys); e != nil {
			return nil, e
		}
		p.Private, p.Public, p.PSK = keys[0], keys[1], keys[2]
		list = append(list, p)
	}
	return list, rows.Err()
}

func (s *store) save(tx *sql.Tx, p peer) error {
	raw, _ := json.Marshal([3]string{p.Private, p.Public, p.PSK})
	encrypted := s.box.Seal(nil, nil, raw, []byte(p.ID))
	_, e := tx.Exec("INSERT INTO clients VALUES(?,?,?,?,?,?) ON CONFLICT(id) DO UPDATE SET name=excluded.name, enabled=excluded.enabled,filter=excluded.filter,keys=excluded.keys", p.ID, p.Name, p.IP, p.Enabled, p.Filter, encrypted)
	if e != nil {
		return e
	}
	if p.Warp {
		_, e = tx.Exec("DELETE FROM warp_exempt WHERE id=?", p.ID)
	} else {
		_, e = tx.Exec("INSERT OR IGNORE INTO warp_exempt VALUES(?)", p.ID)
	}
	return e
}
func (p *peer) rotate() {
	p.Private, p.Public = keyPair()
	p.PSK = base64.StdEncoding.EncodeToString(randomBytes(32))
}
func allocate(subnet string, peers []peer) (string, error) {
	n := netip.MustParsePrefix(subnet)
	used := map[string]bool{}
	for _, p := range peers {
		used[p.IP] = true
	}
	for ip := n.Addr().Next(); n.Contains(ip.Next()); ip = ip.Next() {
		if !used[ip.String()] {
			return ip.String(), nil
		}
	}
	return "", errors.New("Все адреса VPN заняты")
}
func validName(s string) bool {
	return strings.TrimSpace(s) != "" && utf8.RuneCountInString(s) <= 64 && !strings.ContainsAny(s, "\x00\r\n")
}
