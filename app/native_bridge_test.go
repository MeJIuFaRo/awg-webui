package main

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
)

func TestNativeAdminTemplateAndRole(t *testing.T) {
	const route = "/api/v1/native-admin"
	a := backupTestAgent(t)
	a.c.Cascade = "entry.example.org"
	a.c.CascadePort = 51515
	a.native = &nativeBridge{dir: t.TempDir()}
	w := httptest.NewRecorder()
	a.handle(w, httptest.NewRequest("GET", route, nil))
	if w.Code != 200 {
		t.Fatal(w.Code)
	}
	var response struct {
		Config struct {
			HostName, DefaultContainer string
			Containers                 []struct {
				Container string
				AWG       map[string]string
			}
		}
	}
	if json.Unmarshal(w.Body.Bytes(), &response) != nil || len(response.Config.Containers) != 1 {
		t.Fatal("invalid native template")
	}
	config := response.Config
	awg := config.Containers[0].AWG
	if config.HostName != a.c.Host || config.DefaultContainer != "amnezia-awg2" ||
		config.Containers[0].Container != "amnezia-awg2" || awg["port"] != "55424" ||
		awg["protocol_version"] != "3.1" || awg["subnet_address"] != "10.8.1.0" {
		t.Fatal("wrong native server settings")
	}
	for _, s := range []string{"userName", "password", "privateKey", "client_priv_key", "psk_key", "last_config", "cascade_endpoint", a.keys["private"]} {
		if strings.Contains(w.Body.String(), s) {
			t.Fatal("sensitive or client-specific data in template")
		}
	}
	web := newWebServer(seedLegacyHTTPAccount(t, accountHTTPLegacyPassword))
	web.updates.runDir = t.TempDir()
	anon := accountHTTPClient{handler: web.handler()}
	anon.call(t, "GET", route, nil, 401)
	admin, _ := anon.login(t, "admin", accountHTTPLegacyPassword, administrator)
	admin.create(t, "reader", "moderator-password", moderator)
	reader, _ := anon.login(t, "reader", "moderator-password", moderator)
	reader.call(t, "GET", route, nil, 403)
	insecure := admin.request(t, "GET", route, nil)
	insecure.TLS = nil
	if admin.serve(insecure).Code != http.StatusForbidden {
		t.Fatal("allowed HTTP export")
	}
}

func TestNativeExternalKeyLifecycle(t *testing.T) {
	a := backupTestAgent(t)
	p := peer{ID: token(), Name: "Android", IP: "10.8.1.2", Enabled: true, Filter: true, Warp: true}
	p.rotate()
	p.ExternalKey = true
	p.AdminProfile = true
	p.Private = ""
	tx, err := a.s.db.Begin()
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback()
	if err := a.s.save(tx, p); err != nil {
		t.Fatal(err)
	}
	if err := tx.Commit(); err != nil {
		t.Fatal(err)
	}
	list, err := a.s.all()
	if err != nil || len(list) != 2 || !list[1].ExternalKey || !list[1].AdminProfile || list[1].Private != "" {
		t.Fatal("missing external client")
	}
	raw, _ := json.Marshal(a.vpnRecord(list))
	record, err := readVPN(bytes.NewReader(raw))
	if err != nil {
		t.Fatal(err)
	}
	got, err := record.validate(a.c)
	if err != nil || !reflect.DeepEqual(got, list) {
		t.Fatal("native client backup did not round-trip", err)
	}
	record.Clients[0].AdminProfile = true
	if _, err := record.validate(a.c); err == nil {
		t.Fatal("administrative label accepted for an ordinary client")
	}
	record.Clients[0].AdminProfile = false
	record.Clients[1].AdminProfile = false
	record.Clients[1].ExternalKey = false
	if _, err := record.validate(a.c); err == nil {
		t.Fatal("missing private key must require an explicit external client")
	}
	w := httptest.NewRecorder()
	r := httptest.NewRequest("POST", "/api/v1/clients/"+p.ID+"/profile", nil)
	r.SetPathValue("id", p.ID)
	a.handle(w, r)
	if w.Code != 409 || strings.Contains(w.Body.String(), "vpn://") {
		t.Fatal("offered an unusable profile")
	}
	p.rotate()
	if p.ExternalKey || p.AdminProfile || !validPeerKeys(p.Private, p.Public, p.PSK) {
		t.Fatal("rotation did not issue a local key")
	}
}

func TestNativeAdminLabel(t *testing.T) {
	a := backupTestAgent(t)
	list, _ := a.s.all()
	p := peer{ID: token(), Name: "Amnezia 10.8.1.2", IP: "10.8.1.2", Enabled: true}
	p.rotate()
	p.Private, p.ExternalKey = "", true
	tx, err := a.s.db.Begin()
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback()
	if err = a.s.save(tx, p); err != nil || tx.Commit() != nil {
		t.Fatal("could not save app client")
	}
	rows := []object{
		{"clientId": list[0].Public, "userData": object{"clientName": "Admin [Desktop]", "creationDate": "Wed Dec 2"}},
		{"clientId": p.Public, "userData": object{"clientName": "Admin [Android 16]", "creationDate": "Wed Dec 2"}},
	}
	upload := func() []peer {
		t.Helper()
		raw, _ := json.Marshal(rows)
		current, err := a.s.all()
		if err != nil {
			t.Fatal(err)
		}
		changes, err := nativeRenames(current, raw)
		if err != nil || a.renameNativeClients(changes) != nil {
			t.Fatal("could not process app upload", err)
		}
		got, err := a.s.all()
		if err != nil || len(got) != 2 {
			t.Fatal("unexpected list", err)
		}
		return got
	}
	if got := upload(); got[0].AdminProfile || !got[1].AdminProfile {
		t.Fatal("only the new mobile admin profile should be labelled")
	}
	rows[1]["userData"] = object{"clientName": "Phone"}
	if got := upload(); !got[1].AdminProfile || got[1].Name != "Phone" {
		t.Fatal("rename lost admin label")
	}
	if _, err := a.s.db.Exec("DELETE FROM clients WHERE id=?", p.ID); err != nil {
		t.Fatal(err)
	}
	var count int
	if err := a.s.db.QueryRow("SELECT count(*) FROM native_profiles").Scan(&count); err != nil || count != 0 {
		t.Fatal("deleted client retained a label")
	}
}

func TestNativeAdminUpgrade(t *testing.T) {
	path := filepath.Join(t.TempDir(), "peers.db")
	s, err := openStore(path, "")
	if err != nil {
		t.Fatal(err)
	}
	// Simulate older rows. Only the original app naming convention counts.
	for i, name := range []string{"Admin [iOS 18]", "Admin [iOS 18] (2)", "Admin", "Phone", "Admin [Linux]"} {
		p := peer{}
		p.rotate()
		if i != 4 {
			p.Private = ""
		}
		if _, err = s.db.Exec("INSERT INTO clients VALUES(?,?,?,1,1,?,?,?)", token(), name, "10.8.1."+string(rune('1'+i)), p.Private, p.Public, p.PSK); err != nil {
			t.Fatal(err)
		}
	}
	for attempt := 0; attempt < 2; attempt++ {
		s.db.Close()
		s, err = openStore(path, "")
		if err != nil {
			t.Fatal(err)
		}
		list, err := s.all()
		if err != nil || len(list) != 5 {
			t.Fatal("legacy clients", err)
		}
		for i, p := range list {
			if p.AdminProfile != (i < 2) {
				t.Fatal("incorrect legacy label", i, attempt)
			}
		}
		if _, err := s.db.Exec("UPDATE clients SET name='Renamed' WHERE name='Admin [iOS 18]'; UPDATE clients SET name='Admin [Android]' WHERE name='Phone'"); err != nil {
			t.Fatal(err)
		}
	}
	s.db.Close()
}

func TestNativeNameAndConflict(t *testing.T) {
	a := backupTestAgent(t)
	n, err := newNativeBridge(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	a.native = n
	list, _ := a.s.all()
	a.publishNative(list, true)
	if n.dirty || n.psk == "" {
		t.Fatal("initial sync failed")
	}
	list[0].Name = "Phone"
	if err := os.WriteFile(filepath.Join(n.dir, "clientsTable"), nativeUpload(list), 0600); err != nil {
		t.Fatal(err)
	}
	a.readNativeName()
	got, err := a.s.all()
	if err != nil || !reflect.DeepEqual(list, got) {
		t.Fatal("name update failed")
	}
	path := filepath.Join(n.dir, "awg0.conf")
	if err := os.WriteFile(path, []byte("[Interface]\n"), 0600); err != nil {
		t.Fatal(err)
	}
	w := httptest.NewRecorder()
	a.nativeSync(w, httptest.NewRequest("POST", "/native-sync", nil))
	raw, err := os.ReadFile(path)
	if err != nil || w.Code != 409 || !bytes.Equal(raw, nativeConfig(a.c, list)) {
		t.Fatal("invalid snapshot was not rolled back")
	}
	stripped := bytes.Replace(raw, []byte("\nAddress = "+a.c.Subnet+"\n"), []byte("\n"), 1)
	w = httptest.NewRecorder()
	a.nativeSync(w, httptest.NewRequest("POST", "/native-sync", bytes.NewReader(stripped)))
	if w.Code != 409 {
		t.Fatal("no change must not acknowledge a lost revoke")
	}
	if err := os.WriteFile(path, bytes.Split(raw, []byte("[Peer]"))[0], 0600); err != nil {
		t.Fatal(err)
	}
	w = httptest.NewRecorder()
	a.nativeSync(w, httptest.NewRequest("POST", "/native-sync", bytes.NewReader(stripped)))
	if w.Code != 409 {
		t.Fatal("sync accepted a different upload from the one read by awg-quick")
	}
}

func TestNativeRestoreBarrier(t *testing.T) {
	a := backupTestAgent(t)
	root := t.TempDir()
	n, err := newNativeBridge(root)
	if err != nil {
		t.Fatal(err)
	}
	a.native = n
	list, _ := a.s.all()
	a.publishNative(list, true)
	mux := http.NewServeMux()
	a.registerConfigBackup(mux)
	barrier := func(action string) {
		t.Helper()
		w := httptest.NewRecorder()
		mux.ServeHTTP(w, httptest.NewRequest("POST", "/backup/"+action, nil))
		if w.Code != 204 {
			t.Fatal("restore barrier", w.Code)
		}
	}
	barrier("freeze")
	a.native, err = newNativeBridge(root)
	if err != nil {
		t.Fatal(err)
	}
	psk := n.psk
	list[0].Name = "During restore"
	if err := os.WriteFile(filepath.Join(n.dir, "clientsTable"), nativeUpload(list), 0600); err != nil {
		t.Fatal(err)
	}
	a.readNativeName()
	w := httptest.NewRecorder()
	a.nativeSync(w, httptest.NewRequest("POST", "/native-sync", nil))
	if w.Code != 503 {
		t.Fatal("native operations must pause across restarts")
	}
	barrier("thaw")
	a.readNativeName()
	got, err := a.s.all()
	if err != nil || got[0].Name == list[0].Name || restoreInProgress(n.dir) || a.native.psk == "" || a.native.psk == psk {
		t.Fatal("a blocked upload survived recovery")
	}
}
