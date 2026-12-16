package main

import (
	"encoding/json"
	"net"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
)

func TestEgressFallback(t *testing.T) {
	up := warpStatus{
		Enabled: true, Consent: true,
		WGCF:   gatewayState{Mode: "wgcf", IP: "172.29.172.3", State: "connected", Healthy: true},
		Masque: gatewayState{Mode: "masque", IP: "172.29.172.3", State: "connected", Healthy: true},
	}
	test := func(s warpStatus, active, want string) {
		t.Helper()
		mode, ip := chooseGateway(s, active)
		if mode != want || (want == "direct") != (ip == "") {
			t.Errorf("configured %s, want %s, got %s via %q", active, want, mode, ip)
		}
	}
	test(up, "wgcf", "wgcf")
	test(up, "masque", "masque")
	test(up, "direct", "direct")
	off := up
	off.Enabled = false
	test(off, "wgcf", "direct")
	off = up
	off.Consent = false
	test(off, "wgcf", "direct")
	off = up
	off.WGCF.IP = "10.0.0.2"
	test(off, "wgcf", "direct")
	off = up
	off.WGCF.Healthy = false
	test(off, "wgcf", "direct")
	off.Masque.State = "error"
	test(off, "masque", "direct")
	off.WGCF.Healthy = true
	test(off, "wgcf", "wgcf")
	list := []peer{{IP: "10.8.1.1", Enabled: true, Warp: true}, {IP: "10.8.1.2", Enabled: true, Warp: false}, {IP: "10.8.1.3", Enabled: false, Warp: true}}
	if got := warpPeers(up, list); len(got) != 1 || !got["10.8.1.1"] {
		t.Fatal(got)
	}
	up.Enabled = false
	if len(warpPeers(up, list)) != 0 {
		t.Fatal("disabled WARP routes selected")
	}
}

func TestReadWarpGateway(t *testing.T) {
	socket := filepath.Join(t.TempDir(), "control.sock")
	listener, err := net.Listen("unix", socket)
	if err != nil {
		t.Fatal(err)
	}
	type request struct {
		path, source string
		accept       bool
	}
	requests := make(chan request, 3)
	server := &http.Server{Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body struct {
			Source string `json:"source"`
			Accept bool   `json:"accept"`
		}
		if r.Method != http.MethodPost || json.NewDecoder(r.Body).Decode(&body) != nil {
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		requests <- request{r.URL.Path, body.Source, body.Accept}
		g := gatewayReply{
			IP: "172.29.172.3", Active: "direct",
			WGCF:   gatewayState{Mode: "wgcf", State: "off"},
			Masque: gatewayState{Mode: "masque", State: "off"},
		}
		if body.Accept {
			g.Active = "masque"
			g.WGCF.State = "error"
			g.Masque.State, g.Masque.Healthy = "connected", true
		}
		_ = json.NewEncoder(w).Encode(g)
	})}
	go func() { _ = server.Serve(listener) }()
	defer server.Close()
	g := readGateway(socket, "172.29.172.2", true)
	if g.Active != "masque" || g.WGCF.State != "error" || !g.Masque.Healthy || g.WGCF.IP != g.IP || g.Masque.IP != g.IP {
		t.Fatalf("unexpected gateway snapshot: %+v", g)
	}
	if got := <-requests; got != (request{"/connect", "172.29.172.2", true}) {
		t.Fatalf("unexpected connect request: %+v", got)
	}
	g = readGateway(socket, "172.29.172.2", false)
	if g.Active != "direct" || g.WGCF.State != "off" || g.Masque.State != "off" {
		t.Fatalf("unexpected disconnected snapshot: %+v", g)
	}
	if got := <-requests; got != (request{"/disconnect", "", false}) {
		t.Fatalf("unexpected disconnect request: %+v", got)
	}
	g = readGateway(socket, "172.29.172.3", true)
	if g.Active != "direct" || g.WGCF.State != "unavailable" || g.Masque.State != "unavailable" {
		t.Fatalf("accepted AWG's own IP as the gateway: %+v", g)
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
