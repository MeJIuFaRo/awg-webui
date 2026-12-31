package main

import (
	"crypto/aes"
	"crypto/cipher"
	"crypto/ecdh"
	"database/sql"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"net/netip"
	"os"
	"strings"
	"unicode/utf8"

	_ "github.com/mattn/go-sqlite3"
)

type peer struct {
	ID                   string `json:"id"`
	Name                 string `json:"name"`
	IP                   string `json:"ip"`
	Enabled              bool   `json:"enabled"`
	Filter               bool   `json:"filter"`
	Warp                 bool   `json:"warp"`
	ExternalKey          bool   `json:"externalKey,omitempty"`
	AdminProfile         bool   `json:"adminProfile,omitempty"` // Display only. Never grants a panel role or SSH access.
	Handshake            int64  `json:"handshake"`
	EndpointIP           string `json:"endpointIp,omitempty"`
	EndpointPublic       bool   `json:"endpointPublic,omitempty"`
	RX                   uint64 `json:"rx"`
	TX                   uint64 `json:"tx"`
	Public, Private, PSK string `json:"-"`
}

type store struct {
	db *sql.DB
}

const clientSchema = `(
	id TEXT PRIMARY KEY, name TEXT UNIQUE COLLATE NOCASE NOT NULL, ip TEXT UNIQUE NOT NULL,
	enabled INTEGER, filter INTEGER,
	private_key TEXT NOT NULL, public_key TEXT NOT NULL, preshared_key TEXT NOT NULL
)`

func openStore(path, master string) (*store, error) {
	db, e := sql.Open("sqlite3", path+"?_busy_timeout=5000&_journal_mode=WAL&_synchronous=FULL&_secure_delete=on")
	if e != nil {
		return nil, e
	}
	db.SetMaxOpenConns(1)
	if e = initStore(db, path, master); e != nil {
		db.Close()
		return nil, e
	}
	return &store{db}, nil
}

func initStore(db *sql.DB, path, master string) error {
	tx, err := db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	var columns string
	if err = tx.QueryRow(`SELECT coalesce(group_concat(name),'') FROM
		(SELECT name FROM pragma_table_info('clients') ORDER BY cid)`).Scan(&columns); err != nil {
		return err
	}
	// SQLite may have created the database or its WAL with the default umask.
	// Restrict both new and pre-existing files before any plaintext writes.
	if path != ":memory:" {
		for _, suffix := range []string{"", "-wal", "-shm"} {
			if err = os.Chmod(path+suffix, 0600); err != nil && !(suffix != "" && os.IsNotExist(err)) {
				return err
			}
		}
	}
	switch columns {
	case "":
		// A new database starts in automatic mode, even if the first bind fails.
		// Older databases have no vpn_port table until their first migration.
		_, err = tx.Exec("CREATE TABLE clients " + clientSchema + "; " + vpnPortSchema)
	case "id,name,ip,enabled,filter,keys":
		err = migratePeerKeys(tx, master)
	case "id,name,ip,enabled,filter,private_key,public_key,preshared_key":
		// Already migrated. Never require the old master key again.
	default:
		return errors.New("unsupported clients schema")
	}
	if err != nil {
		return err
	}
	// Recreate the cleanup trigger after replacing the legacy clients table.
	// Existing WARP settings and exemptions stay in their original tables.
	if _, err = tx.Exec(`CREATE TABLE IF NOT EXISTS warp_exempt (id TEXT PRIMARY KEY);
		CREATE TABLE IF NOT EXISTS warp_settings (id INTEGER PRIMARY KEY CHECK(id=1), enabled INTEGER NOT NULL, consent INTEGER NOT NULL);
		INSERT OR IGNORE INTO warp_settings VALUES(1,0,0);
		CREATE TRIGGER IF NOT EXISTS cleanup_warp AFTER DELETE ON clients BEGIN DELETE FROM warp_exempt WHERE id=OLD.id; END;
		CREATE TABLE IF NOT EXISTS native_profiles (id TEXT PRIMARY KEY, admin INTEGER NOT NULL);
		CREATE TRIGGER IF NOT EXISTS cleanup_native AFTER DELETE ON clients BEGIN DELETE FROM native_profiles WHERE id=OLD.id; END;`); err != nil {
		return err
	}
	// Older app clients have only their current name. Classify them once,
	// recording negatives too so a later rename cannot change the label.
	if _, err = tx.Exec(`INSERT OR IGNORE INTO native_profiles(id,admin)
		SELECT id, name GLOB 'Admin [[]?*[]]' OR name GLOB 'Admin [[]?*[]] ([0-9]*)'
		FROM clients WHERE private_key=''`); err != nil {
		return err
	}
	return tx.Commit()
}

func validPeerKeys(private, public, psk string) bool {
	if len(private) != 44 || len(psk) != 44 {
		return false
	}
	encoding := base64.StdEncoding.Strict()
	raw, err := encoding.DecodeString(private)
	if err != nil {
		return false
	}
	key, err := ecdh.X25519().NewPrivateKey(raw)
	if err != nil || base64.StdEncoding.EncodeToString(key.PublicKey().Bytes()) != public {
		return false
	}
	raw, err = encoding.DecodeString(psk)
	return err == nil && len(raw) == 32
}

// The native AmneziaVPN client generates the key pair on the phone and
// sends only the public key to the host. Never invent a private key for it.
func validClientKeys(private, public, psk string, external bool) bool {
	if !external {
		return validPeerKeys(private, public, psk)
	}
	_, publicOK := decodeKey(public)
	_, pskOK := decodeKey(psk)
	return private == "" && publicOK && pskOK
}

// Only legacy rows need AES-GCM. Stream into a different table to keep memory
// bounded and preserve row IDs even when earlier peers have been deleted.
func migratePeerKeys(tx *sql.Tx, master string) error {
	if _, err := tx.Exec("CREATE TABLE clients_plain " + clientSchema); err != nil {
		return err
	}
	rows, err := tx.Query("SELECT rowid,id,name,ip,enabled,filter,keys FROM clients ORDER BY rowid")
	if err != nil {
		return err
	}
	defer rows.Close()
	insert, err := tx.Prepare(`INSERT INTO clients_plain(rowid,id,name,ip,enabled,filter,private_key,public_key,preshared_key)
		VALUES(?,?,?,?,?,?,?,?,?)`)
	if err != nil {
		return err
	}
	defer insert.Close()
	var box cipher.AEAD
	for rows.Next() {
		if box == nil {
			key, err := base64.StdEncoding.DecodeString(master)
			if err != nil || len(key) != 32 {
				return errors.New("legacy clients require the original master key from defaults.json")
			}
			block, err := aes.NewCipher(key)
			if err != nil {
				return err
			}
			box, err = cipher.NewGCMWithRandomNonce(block)
			if err != nil {
				return err
			}
		}
		var rowid int64
		var p peer
		var blob []byte
		if err = rows.Scan(&rowid, &p.ID, &p.Name, &p.IP, &p.Enabled, &p.Filter, &blob); err != nil {
			return err
		}
		ip, err := netip.ParseAddr(p.IP)
		if err != nil || !ip.Is4() || p.ID == "" || !validName(p.Name) {
			return fmt.Errorf("invalid legacy client at row %d", rowid)
		}
		raw, err := box.Open(nil, nil, blob, []byte(p.ID))
		if err != nil {
			return fmt.Errorf("cannot decrypt legacy client at row %d: check defaults.json and peers.db", rowid)
		}
		var keys []string
		if json.Unmarshal(raw, &keys) != nil || len(keys) != 3 || !validPeerKeys(keys[0], keys[1], keys[2]) {
			return fmt.Errorf("invalid legacy client keys at row %d", rowid)
		}
		if _, err = insert.Exec(rowid, p.ID, p.Name, p.IP, p.Enabled, p.Filter, keys[0], keys[1], keys[2]); err != nil {
			return err
		}
	}
	if err = rows.Err(); err != nil {
		return err
	}
	_, err = tx.Exec("DROP TABLE clients; ALTER TABLE clients_plain RENAME TO clients")
	return err
}

func (s *store) all() ([]peer, error) {
	rows, e := s.db.Query(`SELECT id,name,ip,enabled,filter,private_key,public_key,preshared_key,
		id NOT IN (SELECT id FROM warp_exempt), id IN (SELECT id FROM native_profiles WHERE admin=1)
		FROM clients ORDER BY rowid`)
	if e != nil {
		return nil, e
	}
	defer rows.Close()
	list := []peer{}
	for rows.Next() {
		var p peer
		if e = rows.Scan(&p.ID, &p.Name, &p.IP, &p.Enabled, &p.Filter, &p.Private, &p.Public, &p.PSK, &p.Warp, &p.AdminProfile); e != nil {
			return nil, e
		}
		p.ExternalKey = p.Private == ""
		list = append(list, p)
	}
	return list, rows.Err()
}

func (s *store) save(tx *sql.Tx, p peer) error {
	if p.AdminProfile && !p.ExternalKey || !validClientKeys(p.Private, p.Public, p.PSK, p.ExternalKey) {
		return errors.New("invalid client keys")
	}
	_, e := tx.Exec(`INSERT INTO clients(id,name,ip,enabled,filter,private_key,public_key,preshared_key)
		VALUES(?,?,?,?,?,?,?,?) ON CONFLICT(id) DO UPDATE SET
		name=excluded.name, enabled=excluded.enabled, filter=excluded.filter,
		private_key=excluded.private_key, public_key=excluded.public_key, preshared_key=excluded.preshared_key`,
		p.ID, p.Name, p.IP, p.Enabled, p.Filter, p.Private, p.Public, p.PSK)
	if e != nil {
		return e
	}
	if p.ExternalKey {
		_, e = tx.Exec("INSERT OR REPLACE INTO native_profiles(id,admin) VALUES(?,?)", p.ID, p.AdminProfile)
	} else {
		_, e = tx.Exec("DELETE FROM native_profiles WHERE id=?", p.ID)
	}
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
	p.ExternalKey = false
	p.AdminProfile = false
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
