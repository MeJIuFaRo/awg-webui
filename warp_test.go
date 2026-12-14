package main

import (
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
)

func TestEgressFallback(t *testing.T) {
	up := warpStatus{Enabled: true, Consent: true, WGCF: gatewayState{Mode: "wgcf", IP: "172.29.172.3", State: "connected", Healthy: true}, Masque: gatewayState{Mode: "masque", IP: "172.29.172.4", State: "connected", Healthy: true}}
	test := func(s warpStatus, name string) {
		t.Helper()
		mode, ip := chooseGateway(s)
		if mode != name || (name == "direct") != (ip == "") {
			t.Errorf("want %s, got %s", name, mode)
		}
	}
	test(up, "wgcf")
	off := up
	off.Enabled = false
	test(off, "direct")
	off = up
	off.Consent = false
	test(off, "direct")
	off = up
	off.WGCF.IP = "10.0.0.2"
	test(off, "masque")
	off = up
	off.WGCF.Healthy = false
	test(off, "masque")
	off.Masque.State = "error"
	test(off, "direct")
	off.WGCF.Healthy = true
	test(off, "wgcf")
	list := []peer{{IP: "10.8.1.1", Enabled: true, Warp: true}, {IP: "10.8.1.2", Enabled: true, Warp: false}, {IP: "10.8.1.3", Enabled: false, Warp: true}}
	if got := warpPeers(up, list); len(got) != 1 || !got["10.8.1.1"] {
		t.Fatal(got)
	}
	up.Enabled = false
	if len(warpPeers(up, list)) != 0 {
		t.Fatal("disabled WARP routes selected")
	}
}
func TestWarpConsent(t *testing.T) {
	a := &agent{}
	w := httptest.NewRecorder()
	a.warpRequest(w, httptest.NewRequest(http.MethodPut, "/api/v1/warp", strings.NewReader(`{"enabled":true}`)), nil)
	if w.Code != 422 || a.warp.Enabled {
		t.Fatal("consent required")
	}
	w = httptest.NewRecorder()
	(&webServer{}).handler().ServeHTTP(w, httptest.NewRequest("GET", "/api/v1/warp", nil))
	if w.Code != 401 {
		t.Fatal("unauthenticated WARP endpoint")
	}
}
func TestExistingClientDefaultsAndExemption(t *testing.T) {
	master, _ := keyPair()
	s, e := openStore(filepath.Join(t.TempDir(), "peers.db"), master)
	if e != nil {
		t.Fatal(e)
	}
	defer s.db.Close()
	p := peer{ID: "first", Name: "first", IP: "10.8.1.1", Enabled: true, Warp: true}
	p.rotate()
	save := func() {
		t.Helper()
		tx, e := s.db.Begin()
		if e != nil {
			t.Fatal(e)
		}
		if s.save(tx, p) != nil || tx.Commit() != nil {
			t.Fatal("failed saving peer")
		}
	}
	check := func(want bool) {
		t.Helper()
		v, e := s.all()
		if e != nil || len(v) != 1 || v[0].Warp != want || v[0].Private != p.Private {
			t.Fatal("incorrect WARP flag or key")
		}
	}
	save()
	check(true)
	p.Warp = false
	save()
	check(false)
	if _, e = s.db.Exec("DELETE FROM clients WHERE id=?", p.ID); e != nil {
		t.Fatal(e)
	}
	var n int
	if e = s.db.QueryRow("SELECT count(*) FROM warp_exempt").Scan(&n); e != nil || n != 0 {
		t.Fatal("stale exemption")
	}
	p.ID = "second"
	p.Warp = true
	save()
	check(true)
}
