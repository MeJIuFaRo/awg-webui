package main

import (
	"errors"
	"path/filepath"
	"testing"
)

func openPortStore(t *testing.T, path string) *store {
	t.Helper()
	s, err := openStore(path, "")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { s.db.Close() })
	return s
}

func TestSelectPortPersistsAndHonorsExplicitOverride(t *testing.T) {
	path := filepath.Join(t.TempDir(), "peers.db")
	s := openPortStore(t, path)
	port, err := s.selectPort(0, func() (int, error) { return 32441, nil })
	if err != nil || port != 32441 {
		t.Fatalf("select initial port: got %d, %v", port, err)
	}
	if err := s.db.Close(); err != nil {
		t.Fatal(err)
	}
	s = openPortStore(t, path)
	for _, test := range []struct{ configured, want int }{{0, 32441}, {443, 443}, {0, 443}} {
		port, err := s.selectPort(test.configured, nil)
		if err != nil || port != test.want {
			t.Fatalf("select configured %d: got %d, %v; want %d", test.configured, port, err, test.want)
		}
	}
}

func TestSelectPortMigratesOlderInstall(t *testing.T) {
	for _, test := range []struct {
		name, data       string
		hasRestoredTable bool
		want             int
	}{
		{name: "without restored_server", want: 55424},
		{name: "without override row", hasRestoredTable: true, want: 55424},
		{name: "with override", hasRestoredTable: true, data: `{"Server":{"config":{"Port":31357}}}`, want: 31357},
		{name: "corrupt override", hasRestoredTable: true, data: `{"Server":{"config":{"Port":1053}}}`},
	} {
		t.Run(test.name, func(t *testing.T) {
			s := openPortStore(t, filepath.Join(t.TempDir(), "peers.db"))
			// Pre-auto installations have clients but no port table.
			if _, err := s.db.Exec("DROP TABLE vpn_port"); err != nil {
				t.Fatal(err)
			}
			if test.hasRestoredTable {
				if _, err := s.db.Exec("CREATE TABLE restored_server (id INTEGER PRIMARY KEY, data TEXT NOT NULL)"); err != nil {
					t.Fatal(err)
				}
				if test.data != "" {
					if _, err := s.db.Exec("INSERT INTO restored_server VALUES(1,?)", test.data); err != nil {
						t.Fatal(err)
					}
				}
			}
			port, err := s.selectPort(0, nil)
			if port != test.want || (err != nil) != (test.want == 0) {
				t.Fatalf("migrate port: got %d, %v; want %d", port, err, test.want)
			}
			if err == nil {
				port, err = s.selectPort(0, nil)
				if err != nil || port != test.want {
					t.Fatalf("read migrated port: got %d, %v; want %d", port, err, test.want)
				}
			}
		})
	}
}

func TestSelectPortRetriesNewInstallation(t *testing.T) {
	path := filepath.Join(t.TempDir(), "peers.db")
	s := openPortStore(t, path)
	busy := errors.New("test: no available port")
	if _, err := s.selectPort(0, func() (int, error) { return 0, busy }); !errors.Is(err, busy) {
		t.Fatalf("port chooser failure was lost: %v", err)
	}
	if err := s.db.Close(); err != nil {
		t.Fatal(err)
	}
	s = openPortStore(t, path)
	if port, err := s.selectPort(0, func() (int, error) { return 49999, nil }); err != nil || port != 49999 {
		t.Fatalf("retry did not select a new port: %d, %v", port, err)
	}
}

func TestSelectPortRejectsInvalidOrCorruptPorts(t *testing.T) {
	s := openPortStore(t, filepath.Join(t.TempDir(), "peers.db"))
	for _, port := range []int{29999, 50000} {
		if _, err := s.selectPort(0, func() (int, error) { return port, nil }); err == nil {
			t.Fatalf("accepted generated port %d outside the range", port)
		}
	}
	for _, port := range []int{-1, 1053, 65536} {
		if _, err := s.selectPort(port, nil); err == nil {
			t.Fatalf("accepted invalid configured port %d", port)
		}
	}
	if port, err := s.selectPort(0, func() (int, error) { return 30000, nil }); err != nil || port != 30000 {
		t.Fatalf("failed selection left a stored value: %d, %v", port, err)
	}
	if _, err := s.db.Exec(`PRAGMA ignore_check_constraints=ON;
		UPDATE vpn_port SET port=1053;
		PRAGMA ignore_check_constraints=OFF;`); err != nil {
		t.Fatal(err)
	}
	if _, err := s.selectPort(0, nil); err == nil {
		t.Fatal("accepted a corrupt saved port")
	}
	if port, err := s.selectPort(65535, nil); err != nil || port != 65535 {
		t.Fatalf("explicit port failed to replace corrupt saved value: %d, %v", port, err)
	}
}
