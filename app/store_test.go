package main

import (
	"bytes"
	"crypto/aes"
	"crypto/cipher"
	"database/sql"
	"encoding/base64"
	"encoding/json"
	"maps"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"
)

func TestServerIdentityWithoutMaster(t *testing.T) {
	path := filepath.Join(t.TempDir(), "defaults.json")
	d, err := defaultsAt(path)
	if err != nil {
		t.Fatal(err)
	}
	if _, exists := d["master"]; exists || !validPeerKeys(d["private"], d["public"], d["HeaderProtectionKey"]) {
		t.Fatal("expected server keys without a master key")
	}
	if again, err := defaultsAt(path); err != nil || !maps.Equal(again, d) {
		t.Fatal("server identity changed on restart")
	}
	d["master"] = base64.StdEncoding.EncodeToString(randomBytes(32))
	legacy, err := json.Marshal(d)
	if err != nil {
		t.Fatal(err)
	}
	if err = os.WriteFile(path, legacy, 0600); err != nil {
		t.Fatal(err)
	}
	if again, err := defaultsAt(path); err != nil || !maps.Equal(again, d) {
		t.Fatal("legacy identity cannot be used for migration")
	}
	if after, err := os.ReadFile(path); err != nil || !bytes.Equal(legacy, after) {
		t.Fatal("legacy identity file was rewritten")
	}
}

// Reproduce the on-disk format used before the plaintext migration, including
// the peer ID as authenticated data and gaps in the original row IDs.
func legacyPeers(t *testing.T) (string, string, []peer, cipher.AEAD) {
	t.Helper()
	path := filepath.Join(t.TempDir(), "peers.db")
	db, err := sql.Open("sqlite3", path)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if _, err = db.Exec(`CREATE TABLE clients(id TEXT PRIMARY KEY, name TEXT UNIQUE COLLATE NOCASE NOT NULL, ip TEXT UNIQUE NOT NULL, enabled INTEGER, filter INTEGER, keys BLOB NOT NULL);
		CREATE TABLE warp_exempt(id TEXT PRIMARY KEY);
		CREATE TABLE warp_settings(id INTEGER PRIMARY KEY CHECK(id=1), enabled INTEGER NOT NULL, consent INTEGER NOT NULL);
		INSERT INTO warp_settings VALUES(1,1,1);
		INSERT INTO warp_exempt VALUES('z');
		CREATE TRIGGER cleanup_warp AFTER DELETE ON clients BEGIN DELETE FROM warp_exempt WHERE id=OLD.id; END;`); err != nil {
		t.Fatal(err)
	}
	key := randomBytes(32)
	block, err := aes.NewCipher(key)
	if err != nil {
		t.Fatal(err)
	}
	box, err := cipher.NewGCMWithRandomNonce(block)
	if err != nil {
		t.Fatal(err)
	}
	peers := []peer{
		{ID: "z", Name: "Телефон", IP: "10.8.1.9", Enabled: true},
		{ID: "a", Name: "Laptop", IP: "10.8.1.2", Filter: true, Warp: true},
	}
	for i := range peers {
		p := &peers[i]
		p.rotate()
		raw, err := json.Marshal([3]string{p.Private, p.Public, p.PSK})
		if err != nil {
			t.Fatal(err)
		}
		blob := box.Seal(nil, nil, raw, []byte(p.ID))
		if _, err = db.Exec("INSERT INTO clients(rowid,id,name,ip,enabled,filter,keys) VALUES(?,?,?,?,?,?,?)", 7+34*i, p.ID, p.Name, p.IP, p.Enabled, p.Filter, blob); err != nil {
			t.Fatal(err)
		}
	}
	return path, base64.StdEncoding.EncodeToString(key), peers, box
}

func TestMigratePeerKeys(t *testing.T) {
	path, master, peers, _ := legacyPeers(t)
	for _, key := range []string{master, "", "ignored-once-migrated"} {
		s, err := openStore(path, key)
		if err != nil {
			t.Fatal(err)
		}
		if runtime.GOOS != "windows" {
			for _, suffix := range []string{"", "-wal", "-shm"} {
				info, err := os.Stat(path + suffix)
				if err != nil || info.Mode().Perm() != 0600 {
					t.Errorf("unsafe permissions on peers.db%s: %v", suffix, err)
				}
			}
		}
		got, err := s.all()
		if err != nil || !slices.Equal(got, peers) {
			t.Fatalf("migration changed peers, order or WARP exemptions: %v", err)
		}
		var count int
		if err = s.db.QueryRow("SELECT count(*) FROM pragma_table_info('clients') WHERE name='keys'").Scan(&count); err != nil || count != 0 {
			t.Fatal("legacy keys column still present")
		}
		for i, p := range peers {
			var rowid int
			var private, public, psk string
			if err = s.db.QueryRow("SELECT rowid,private_key,public_key,preshared_key FROM clients WHERE id=?", p.ID).Scan(&rowid, &private, &public, &psk); err != nil {
				t.Fatal(err)
			}
			if rowid != 7+34*i || private != p.Private || public != p.Public || psk != p.PSK {
				t.Error("client row ID or keys changed")
			}
		}
		var enabled, consent bool
		if err = s.db.QueryRow("SELECT enabled,consent FROM warp_settings WHERE id=1").Scan(&enabled, &consent); err != nil || !enabled || !consent {
			t.Error("WARP settings lost")
		}
		if err = s.db.Close(); err != nil {
			t.Fatal(err)
		}
	}
}

func TestLegacyStoreBeforeWarp(t *testing.T) {
	for _, empty := range []bool{false, true} {
		path, master, peers, _ := legacyPeers(t)
		db, err := sql.Open("sqlite3", path)
		if err != nil {
			t.Fatal(err)
		}
		if _, err = db.Exec("DROP TRIGGER cleanup_warp; DROP TABLE warp_settings; DROP TABLE warp_exempt"); err != nil {
			t.Fatal(err)
		}
		peers[0].Warp = true
		if empty {
			if _, err = db.Exec("DELETE FROM clients"); err != nil {
				t.Fatal(err)
			}
			master, peers = "", nil
		}
		if err = db.Close(); err != nil {
			t.Fatal(err)
		}
		s, err := openStore(path, master)
		if err != nil {
			t.Fatal(err)
		}
		if got, err := s.all(); err != nil || !slices.Equal(got, peers) {
			t.Errorf("migration from pre-WARP database (empty=%v) failed: %v", empty, err)
		}
		if err = s.db.Close(); err != nil {
			t.Fatal(err)
		}
	}
}

func TestMigratedPeerRotationAndRemoval(t *testing.T) {
	path, master, peers, _ := legacyPeers(t)
	s, err := openStore(path, master)
	if err != nil {
		t.Fatal(err)
	}
	defer s.db.Close()
	peers[0].rotate()
	tx, err := s.db.Begin()
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback()
	if err = s.save(tx, peers[0]); err != nil {
		t.Fatal(err)
	}
	if err = tx.Commit(); err != nil {
		t.Fatal(err)
	}
	if got, err := s.all(); err != nil || !slices.Equal(got, peers) {
		t.Fatal("rotation did not persist all keys in place")
	}
	if _, err = s.db.Exec("DELETE FROM clients WHERE id=?", peers[0].ID); err != nil {
		t.Fatal(err)
	}
	var count int
	if err = s.db.QueryRow("SELECT count(*) FROM warp_exempt").Scan(&count); err != nil || count != 0 {
		t.Fatal("WARP cleanup trigger missing after migration")
	}
}

func TestPeerMigrationRollback(t *testing.T) {
	for failure, reason := range map[string]string{
		"missing master": "original master key", "bad encoding": "original master key",
		"wrong master": "cannot decrypt", "short ciphertext": "cannot decrypt", "wrong peer ID": "cannot decrypt",
		"missing key": "invalid legacy client keys", "extra key": "invalid legacy client keys",
		"mismatched public key": "invalid legacy client keys", "invalid PSK": "invalid legacy client keys",
		"unknown column": "unsupported clients schema", "late SQL error": "late error",
	} {
		t.Run(failure, func(t *testing.T) {
			path, master, peers, box := legacyPeers(t)
			db, err := sql.Open("sqlite3", path)
			if err != nil {
				t.Fatal(err)
			}
			defer db.Close()
			p := peers[1]
			var blob []byte
			if err = db.QueryRow("SELECT keys FROM clients WHERE id=?", p.ID).Scan(&blob); err != nil {
				t.Fatal(err)
			}
			badMaster := master
			switch failure {
			case "missing master":
				badMaster = ""
			case "bad encoding":
				badMaster = "*"
			case "wrong master":
				badMaster = base64.StdEncoding.EncodeToString(randomBytes(32))
			case "short ciphertext":
				blob = blob[:3]
			case "wrong peer ID":
				if err = db.QueryRow("SELECT keys FROM clients WHERE id=?", peers[0].ID).Scan(&blob); err != nil {
					t.Fatal(err)
				}
			case "unknown column":
				if _, err = db.Exec("ALTER TABLE clients ADD COLUMN future_data TEXT"); err != nil {
					t.Fatal(err)
				}
			case "late SQL error":
				_, err = db.Exec(`CREATE TRIGGER reject_settings BEFORE INSERT ON warp_settings BEGIN SELECT RAISE(ABORT,'late error'); END;`)
				if err != nil {
					t.Fatal(err)
				}
			default:
				keys := map[string][]string{
					"missing key":           {p.Private, p.Public},
					"extra key":             {p.Private, p.Public, p.PSK, "unexpected"},
					"mismatched public key": {p.Private, peers[0].Public, p.PSK},
					"invalid PSK":           {p.Private, p.Public, "invalid"},
				}
				raw, err := json.Marshal(keys[failure])
				if err != nil {
					t.Fatal(err)
				}
				blob = box.Seal(nil, nil, raw, []byte(p.ID))
			}
			if _, err = db.Exec("UPDATE clients SET keys=? WHERE id=?", blob, p.ID); err != nil {
				t.Fatal(err)
			}
			if s, err := openStore(path, badMaster); err == nil {
				s.db.Close()
				t.Fatal("migration unexpectedly succeeded")
			} else if strings.Contains(err.Error(), master) || strings.Contains(err.Error(), p.Private) || strings.Contains(err.Error(), p.PSK) {
				t.Fatal("migration error exposed key material")
			} else if !strings.Contains(err.Error(), reason) {
				t.Fatalf("unexpected migration error: %v", err)
			}
			var count int
			var original []byte
			if err = db.QueryRow("SELECT count(*), (SELECT keys FROM clients WHERE id=?) FROM clients", p.ID).Scan(&count, &original); err != nil || count != 2 || !bytes.Equal(original, blob) {
				t.Fatalf("original encrypted clients not preserved: %v", err)
			}
			if err = db.QueryRow("SELECT count(*) FROM warp_exempt WHERE id='z'").Scan(&count); err != nil || count != 1 {
				t.Fatal("WARP exemptions lost on rollback")
			}
			if err = db.QueryRow("SELECT count(*) FROM sqlite_schema WHERE name='clients_plain'").Scan(&count); err != nil || count != 0 {
				t.Fatal("partial plaintext table survived rollback")
			}
		})
	}
}
