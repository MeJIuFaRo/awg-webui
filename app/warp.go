package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"log"
	"net"
	"net/http"
	"net/netip"
	"strings"
	"time"
)

// This table is private to the VPN network namespace. A throw route falls
// through to the normal Docker default route on both WARP failures.
const warpTable = "51880"
const warpPriority = "20120"

type gatewayState struct {
	Mode    string `json:"mode"`
	State   string `json:"state"`
	Healthy bool   `json:"healthy"`
	Error   string `json:"error,omitempty"`
	IP      string `json:"ip,omitempty"`
}
type warpStatus struct {
	Enabled bool         `json:"enabled"`
	Consent bool         `json:"consent"`
	Active  string       `json:"active"`
	WGCF    gatewayState `json:"wgcf"`
	Masque  gatewayState `json:"masque"`
	Error   string       `json:"error,omitempty"`
}

func chooseGateway(s warpStatus) (string, string) {
	if s.Enabled && s.Consent {
		for _, g := range []gatewayState{s.WGCF, s.Masque} {
			if g.Healthy && g.State == "connected" && gatewayAddress(g.IP) {
				return g.Mode, g.IP
			}
		}
	}
	return "direct", ""
}
func gatewayAddress(ip string) bool {
	a, e := netip.ParseAddr(ip)
	return e == nil && netip.MustParsePrefix("172.29.172.0/24").Contains(a) && a.As4()[3] > 1 && a.As4()[3] < 255
}
func bridgeAddress() string {
	nic, e := net.InterfaceByName("eth0")
	if e != nil {
		return ""
	}
	ips, e := nic.Addrs()
	if e != nil {
		return ""
	}
	for _, v := range ips {
		addr, _, _ := strings.Cut(v.String(), "/")
		if gatewayAddress(addr) {
			return addr
		}
	}
	return ""
}
func readGateway(mode, source string, enabled bool) gatewayState {
	unavailable := gatewayState{Mode: mode, State: "unavailable", Error: "Шлюз не отвечает"}
	if !gatewayAddress(source) {
		return unavailable
	}
	client := unixClient("/run/" + mode + "/control.sock")
	defer client.CloseIdleConnections()
	path := "/disconnect"
	message := object{}
	if enabled {
		path = "/connect"
		message = object{"source": source, "accept": true}
	}
	b, _ := json.Marshal(message)
	ctx, cancel := context.WithTimeout(context.Background(), 1500*time.Millisecond)
	defer cancel()
	req, _ := http.NewRequestWithContext(ctx, "POST", "http://gateway"+path, bytes.NewReader(b))
	req.Header.Set("Content-Type", "application/json")
	r, e := client.Do(req)
	if e != nil {
		return unavailable
	}
	defer r.Body.Close()
	var g gatewayState
	if r.StatusCode != 200 || json.NewDecoder(r.Body).Decode(&g) != nil || g.Mode != mode || !gatewayAddress(g.IP) || g.IP == source {
		return unavailable
	}
	return g
}

func warpPeers(s warpStatus, peers []peer) map[string]bool {
	ids := map[string]bool{}
	if s.Enabled && s.Consent {
		for _, p := range peers {
			if p.Enabled && p.Warp {
				ids[p.IP] = true
			}
		}
	}
	return ids
}

type warpManager struct {
	warpStatus
	nextHop     string
	initialized bool
	rules       map[string]bool
}

func (m *warpManager) apply(peers []peer) error {
	mode, hop := chooseGateway(m.warpStatus)
	if !m.initialized {
		raw, e := command("ip", "-j", "-4", "rule", "show", "pref", warpPriority)
		if e != nil {
			return e
		}
		var rows []struct{ Src, Table, Iif string }
		if e = json.Unmarshal([]byte(raw), &rows); e != nil {
			return e
		}
		m.rules = make(map[string]bool)
		for _, row := range rows {
			addr, e := netip.ParseAddr(row.Src)
			if e != nil || !addr.Is4() || row.Table != warpTable || row.Iif != "awg0" {
				return errors.New("conflict with existing policy")
			}
			m.rules[row.Src] = true
		}
	}
	if !m.initialized || m.nextHop != hop {
		candidate := m.warpStatus
		for {
			args := []string{"-4", "route", "replace", "table", warpTable}
			if hop == "" {
				args = append(args, "throw", "default")
			} else {
				args = append(args, "default", "via", hop, "dev", "eth0", "mtu", "1280")
			}
			if _, e := command("ip", args...); e == nil {
				break
			} else if hop == "" {
				m.initialized = false
				return e
			}
			m.Error = "Маршрут через " + mode + " недоступен. Выбран резервный выход."
			if mode == "wgcf" {
				candidate.WGCF.Healthy = false
			} else {
				candidate.Masque.Healthy = false
			}
			mode, hop = chooseGateway(candidate)
		}
		m.nextHop = hop
		m.initialized = true
	}
	if m.Active != mode {
		log.Printf("VPN egress: %s", mode)
	}
	m.Active = mode
	want := warpPeers(m.warpStatus, peers)
	update := func(action, ip string) error {
		addr, e := netip.ParseAddr(ip)
		if e != nil || !addr.Is4() {
			return errors.New("invalid peer address")
		}
		_, e = command("ip", "-4", "rule", action, "pref", warpPriority, "iif", "awg0", "from", addr.String()+"/32", "lookup", warpTable)
		return e
	}
	for ip := range m.rules {
		if !want[ip] {
			if e := update("del", ip); e != nil {
				return e
			}
			delete(m.rules, ip)
		}
	}
	for ip := range want {
		if !m.rules[ip] {
			if e := update("add", ip); e != nil {
				return e
			}
			m.rules[ip] = true
		}
	}
	return nil
}

// Called with the agent lock held. No IP, username or profile from a browser
// is used as a command argument or sent to a gateway.
func (a *agent) refreshWarp(peers []peer) error {
	m := &a.warp
	source := bridgeAddress()
	enabled := m.Enabled && m.Consent
	wg := make(chan gatewayState, 1)
	go func() { wg <- readGateway("wgcf", source, enabled) }()
	m.Masque = readGateway("masque", source, enabled)
	m.WGCF = <-wg
	m.Error = ""
	if e := m.apply(peers); e != nil {
		m.Error = "Не удалось обновить маршрут WARP"
		return e
	}
	return nil
}

func (a *agent) monitorWarp(ctx context.Context, done chan<- struct{}) {
	defer close(done)
	ticker := time.NewTicker(5 * time.Second)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
		}
		a.mu.Lock()
		if ctx.Err() == nil && (a.warp.Enabled || a.warp.Error != "" || a.warp.WGCF.State != "off" || a.warp.Masque.State != "off") {
			peers, err := a.s.all()
			if err == nil {
				err = a.refreshWarp(peers)
			}
			if err != nil {
				log.Print("WARP status refresh failed")
			}
		}
		a.mu.Unlock()
	}
}

func (a *agent) warpRequest(w http.ResponseWriter, r *http.Request, peers []peer) {
	m := &a.warp
	if r.Method == "PUT" {
		var v struct {
			Enabled *bool
			Accept  bool
		}
		if !decode(w, r, &v) {
			return
		}
		if v.Enabled == nil {
			failure(w, 400, "Укажите состояние WARP")
			return
		}
		if *v.Enabled && !m.Consent && !v.Accept {
			failure(w, 422, "Требуется подтверждение условий Cloudflare")
			return
		}
		consent := m.Consent || (*v.Enabled && v.Accept)
		if _, e := a.s.db.Exec("UPDATE warp_settings SET enabled=?,consent=? WHERE id=1", *v.Enabled, consent); e != nil {
			failure(w, 500, "Не удалось сохранить настройку WARP")
			return
		}
		m.Enabled = *v.Enabled
		m.Consent = consent
		if e := a.refreshWarp(peers); e != nil {
			log.Print("warp route: ", e)
		}
	}
	respond(w, 200, m.warpStatus)
}
