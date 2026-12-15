package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
)

func backupTestAgent(t *testing.T) *agent {
	t.Helper()
	t.Setenv("AWG_PORT", "55424")
	dir := t.TempDir()
	k, err := defaultsAt(filepath.Join(dir, "identity.json"))
	if err != nil {
		t.Fatal(err)
	}
	c, err := loadConfig("vpn.example.com", k)
	if err != nil {
		t.Fatal(err)
	}
	s, err := openStore(filepath.Join(dir, "test.db"), "")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { s.db.Close() })
	if _, err = s.selectPort(c.Port, nil); err != nil {
		t.Fatal(err)
	}
	a := &agent{c: c, installation: c, s: s, keys: k}
	if err = a.loadRestoredServer(); err != nil {
		t.Fatal(err)
	}
	p := peer{ID: token(), IP: "10.8.1.1", Name: "Дом", Enabled: true, Warp: false, Filter: true}
	p.rotate()
	tx, err := s.db.Begin()
	if err != nil {
		t.Fatal(err)
	}
	if err = s.save(tx, p); err != nil {
		t.Fatal(err)
	}
	if err = tx.Commit(); err != nil {
		t.Fatal(err)
	}
	return a
}
func TestServerArchiveRoundTrip(t *testing.T) {
	a := backupTestAgent(t)
	peers, err := a.s.all()
	if err != nil {
		t.Fatal(err)
	}
	m := http.NewServeMux()
	a.registerConfigBackup(m)
	w := httptest.NewRecorder()
	m.ServeHTTP(w, httptest.NewRequest("GET", "/backup", nil))
	if w.Code != 200 || bytes.Contains(w.Body.Bytes(), []byte("master")) {
		t.Fatal("missing or unsafe VPN export")
	}
	raw := w.Body.Bytes()
	data, err := readVPN(bytes.NewReader(raw))
	if err != nil {
		t.Fatal(err)
	}
	list, err := data.validate(a.c)
	if err != nil || !reflect.DeepEqual(list, peers) {
		t.Fatal("peer round trip", err)
	}
	for _, bad := range [][]byte{
		bytes.Replace(raw, []byte(`"enabled":true`), []byte(`"enabled":null`), 1),
		bytes.Replace(raw, []byte(`"filter":true,`), nil, 1),
		bytes.Replace(raw, []byte(`"warpEnabled":false`), []byte(`"warpEnabled":false,"warpEnabled":true`), 1),
		bytes.Replace(raw, []byte(`"warp":false`), []byte(`"warp":0`), 1),
		append(append([]byte{}, raw...), []byte("{}")...),
	} {
		r := httptest.NewRecorder()
		m.ServeHTTP(r, httptest.NewRequest("POST", "/backup/validate", bytes.NewReader(bad)))
		if r.Code != 400 {
			t.Fatalf("invalid record accepted (%d)", r.Code)
		}
	}
	for _, damage := range []func(*vpnRecord){
		func(v *vpnRecord) { v.Clients[0].IP = "10.8.1.255" },
		func(v *vpnRecord) { v.Clients[0].PSK = "invalid" },
		func(v *vpnRecord) { v.Clients[0].Public = v.Server.Public },
		func(v *vpnRecord) { v.Clients = append(v.Clients, v.Clients[0]) },
		func(v *vpnRecord) { v.Server.Config.Host = "bad\nname" },
		func(v *vpnRecord) { v.Server.Config.Params["Unknown"] = "x" },
		func(v *vpnRecord) { v.Server.Config.Params = nil },
		func(v *vpnRecord) { v.Server.Config.Port = 1053 },
		func(v *vpnRecord) { v.Server.Config.Params["Jc"] = "1\nPrivateKey = x" },
	} {
		v, err := readVPN(bytes.NewReader(raw))
		if err != nil {
			t.Fatal(err)
		}
		damage(&v)
		if _, err = v.validate(a.c); err == nil {
			t.Fatal("damaged archive accepted")
		}
	}
}

func TestRestoreArchivePortValidation(t *testing.T) {
	a := backupTestAgent(t)
	peers, err := a.s.all()
	if err != nil {
		t.Fatal(err)
	}
	mux := http.NewServeMux()
	a.registerConfigBackup(mux)
	archive := a.vpnRecord(peers)
	archive.Server.Config.Port = 44555
	request := func(route string, archive vpnRecord) *httptest.ResponseRecorder {
		t.Helper()
		raw, err := json.Marshal(archive)
		if err != nil {
			t.Fatal(err)
		}
		w := httptest.NewRecorder()
		mux.ServeHTTP(w, httptest.NewRequest("POST", route, bytes.NewReader(raw)))
		return w
	}

	for _, route := range []string{"/backup/validate", "/backup/restore"} {
		w := request(route, archive)
		if w.Code != 400 || !strings.Contains(w.Body.String(), "AWG_PORT=44555") || !strings.Contains(w.Body.String(), "55424") {
			t.Fatalf("%s did not report the manual port conflict: %d %s", route, w.Code, w.Body)
		}
	}

	calls := 0
	a.probePort = func(port int, reserve bool) error {
		calls++
		if reserve != (calls == 2) {
			t.Fatal("only applying a restore should reserve the port")
		}
		if port != 44555 {
			t.Fatalf("probed port %d, want 44555", port)
		}
		if calls > 1 {
			return errors.New("test UDP port is busy")
		}
		return nil
	}
	w := request("/backup/validate", archive)
	var summary vpnSummary
	if w.Code != 200 || json.Unmarshal(w.Body.Bytes(), &summary) != nil || summary.Port != 44555 || calls != 1 {
		t.Fatalf("valid port missing from preview: %d %s (probes: %d)", w.Code, w.Body, calls)
	}
	w = request("/backup/restore", archive)
	if w.Code != 400 || !strings.Contains(w.Body.String(), "test UDP port is busy") || calls != 2 {
		t.Fatalf("restore did not recheck the port: %d %s (probes: %d)", w.Code, w.Body, calls)
	}
	port, err := a.s.selectPort(0, nil)
	if err != nil || port != a.c.Port || port != 55424 {
		t.Fatalf("preview or rejected restore changed port: %d, %v", port, err)
	}

	for _, port := range []int{1023, 1053, 65536} {
		invalid := archive
		invalid.Server.Config.Port = port
		if w := request("/backup/validate", invalid); w.Code != 400 {
			t.Fatalf("invalid port %d was accepted: %d %s", port, w.Code, w.Body)
		}
	}
	badDNS := archive
	badDNS.Server.Config.DNS = "172.29.172.253"
	if w := request("/backup/validate", badDNS); w.Code != 400 || !strings.Contains(w.Body.String(), "AWG_DNS") {
		t.Fatalf("invalid DNS with a changed port was accepted: %d %s", w.Code, w.Body)
	}
	if calls != 2 {
		t.Fatalf("invalid archives reached the port probe: %d probes", calls)
	}
	matching := archive
	matching.Server.Config.Port = a.c.Port
	if w := request("/backup/validate", matching); w.Code != 200 || calls != 2 {
		t.Fatalf("matching port was probed or rejected: %d %s (probes: %d)", w.Code, w.Body, calls)
	}
}

func TestReplaceVPNAtomicAndDurable(t *testing.T) {
	a := backupTestAgent(t)
	peers, err := a.s.all()
	if err != nil {
		t.Fatal(err)
	}
	orig := a.vpnRecord(peers)
	next := a.vpnRecord(peers)
	next.Server.Config.Host = "restored.example.org"
	next.Server.Config.Port = 41042
	next.Server.Private, next.Server.Public = keyPair()
	next.Clients[0].Name = "office"
	next.Clients[0].Warp = true
	next.Clients[0].ID = token()
	incoming, err := next.validate(a.c)
	if err != nil {
		t.Fatal(err)
	}
	attempts := 0
	if err = a.replaceVPN(next, incoming, func(d vpnRecord, _ []peer) error {
		attempts++
		if attempts == 1 {
			return errors.New("AWG unavailable")
		}
		if !reflect.DeepEqual(d, orig) {
			t.Error("wrong rollback")
		}
		return nil
	}); err == nil || attempts != 2 {
		t.Fatal("missing rollback")
	}
	same, err := a.s.all()
	if err != nil || !reflect.DeepEqual(same, peers) || a.c.Host != orig.Server.Config.Host || a.c.Port != orig.Server.Config.Port {
		t.Fatal("failed restore mutated state")
	}
	port, err := a.s.selectPort(0, nil)
	if err != nil || port != orig.Server.Config.Port {
		t.Fatalf("failed restore mutated saved port: %d, %v", port, err)
	}
	if err = a.replaceVPN(next, incoming, func(vpnRecord, []peer) error { return nil }); err != nil {
		t.Fatal(err)
	}
	port, err = a.s.selectPort(0, nil)
	if err != nil || port != next.Server.Config.Port {
		t.Fatalf("successful restore did not save port: %d, %v", port, err)
	}
	a.installation.Port = port
	a.c = a.installation
	a.keys["private"], a.keys["public"] = keyPair()
	if err = a.loadRestoredServer(); err != nil {
		t.Fatal(err)
	}
	saved, err := a.s.all()
	if err != nil || !reflect.DeepEqual(a.vpnRecord(saved), next) {
		t.Fatal("restarting lost restored settings")
	}
	v := profile(a.c, a.keys["public"], saved[0])
	if !bytes.Contains([]byte(v["config"].(string)), []byte("restored.example.org:")) {
		t.Fatal("profile endpoint not restored")
	}
	public, _ := json.Marshal(saved)
	if bytes.Contains(public, []byte(saved[0].Private)) {
		t.Fatal("private key visible in status")
	}
}
