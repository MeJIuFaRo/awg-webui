package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"net"
	"net/http"
	"net/netip"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/MeJIuFaRo/awg-webui/loglevel"
	"github.com/MeJIuFaRo/awg-webui/portbind"
)

type agent struct {
	native       *nativeBridge
	warp         warpManager
	mu           sync.Mutex
	restart      chan struct{}
	c            config
	installation config
	probePort    func(int, bool) error
	keys         map[string]string
	s            *store
	started      time.Time
}

func command(name string, args ...string) (string, error) {
	return timedCommand(8*time.Second, name, args...)
}

func timedCommand(timeout time.Duration, name string, args ...string) (string, error) {
	ctx, cancel := context.WithTimeout(context.Background(), timeout)
	defer cancel()
	b, err := exec.CommandContext(ctx, name, args...).Output()
	if err != nil {
		return "", fmt.Errorf("%s %s: %w", name, args[0], err)
	}
	return string(b), nil
}
func syncPeers(c config, key string, list []peer) error {
	path := "/run/awg0.conf"
	if err := atomicWrite(path, []byte(serverConfig(c, key, list)), 0600); err != nil {
		return err
	}
	defer os.Remove(path)
	if _, err := command("awg", "syncconf", "awg0", path); err != nil {
		return err
	}
	port, err := command("awg", "show", "awg0", "listen-port")
	if err != nil || strings.TrimSpace(port) != strconv.Itoa(c.Port) {
		return fmt.Errorf("AWG failed to listen on UDP port %d", c.Port)
	}
	active, err := command("awg", "show", "awg0", "peers")
	if err != nil {
		return err
	}
	expect := map[string]bool{}
	for _, p := range list {
		if p.Enabled {
			expect[p.Public] = true
		}
	}
	applied := strings.Fields(active)
	for _, pub := range applied {
		if !expect[pub] {
			return errors.New("unexpected peer in kernel")
		}
		delete(expect, pub)
	}
	if len(expect) != 0 {
		return errors.New("missing peer after apply")
	}
	loglevel.Debugf("AWG configuration verified, enabled peers=%d", len(applied))
	return nil
}
func iptables(table, chain string, rules ...string) error {
	args := []string{"-w", "3", "-t", table, "-C", chain}
	if _, e := command("iptables", append(args, rules...)...); e == nil {
		return nil
	}
	args[4] = "-A"
	_, e := command("iptables", append(args, rules...)...)
	return e
}
func network(c config) error {
	if _, e := command("ip", "address", "replace", c.Subnet, "dev", "awg0"); e != nil {
		return e
	}
	if _, e := command("ip", "link", "set", "dev", "awg0", "mtu", strconv.Itoa(c.MTU), "up"); e != nil {
		return e
	}
	for _, proto := range []string{"udp", "tcp"} {
		if e := iptables("nat", "PREROUTING", "-i", "awg0", "-s", c.Subnet, "-d", c.DNS, "-p", proto, "--dport", "53", "-j", "REDIRECT", "--to-ports", "1053"); e != nil {
			return e
		}
		if e := iptables("filter", "INPUT", "!", "-i", "awg0", "-p", proto, "--dport", "1053", "-j", "DROP"); e != nil {
			return e
		}
		if e := iptables("filter", "INPUT", "-i", "awg0", "-p", proto, "--dport", "1053", "-j", "ACCEPT"); e != nil {
			return e
		}
	}
	if e := iptables("filter", "INPUT", "-i", "awg0", "-j", "DROP"); e != nil {
		return e
	}
	if e := iptables("filter", "FORWARD", "-i", "awg0", "-o", "awg0", "-j", "DROP"); e != nil {
		return e
	}
	for _, dst := range []string{"0.0.0.0/8", "10.0.0.0/8", "100.64.0.0/10", "127.0.0.0/8", "169.254.0.0/16", "172.16.0.0/12", "192.168.0.0/16", "224.0.0.0/4", "240.0.0.0/4"} {
		if e := iptables("filter", "FORWARD", "-i", "awg0", "-d", dst, "-j", "DROP"); e != nil {
			return e
		}
	}
	if e := iptables("filter", "FORWARD", "-i", "awg0", "-o", "eth0", "-s", c.Subnet, "-j", "ACCEPT"); e != nil {
		return e
	}
	if e := iptables("filter", "FORWARD", "-i", "eth0", "-o", "awg0", "-m", "conntrack", "--ctstate", "ESTABLISHED,RELATED", "-j", "ACCEPT"); e != nil {
		return e
	}
	return iptables("nat", "POSTROUTING", "-s", c.Subnet, "-o", "eth0", "-j", "MASQUERADE")
}
func unixClient(path string) *http.Client {
	return &http.Client{Transport: &http.Transport{DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
		return (&net.Dialer{Timeout: 3 * time.Second}).DialContext(ctx, "unix", path)
	}, DisableCompression: true}, Timeout: 110 * time.Second}
}

var dnsClient = unixClient(sockDNS)

func exempt(list []peer) error {
	ips := []string{}
	for _, p := range list {
		if p.Enabled && !p.Filter {
			ips = append(ips, p.IP)
		}
	}
	b, _ := json.Marshal(object{"ips": ips})
	ctx, cancel := context.WithTimeout(context.Background(), 12*time.Second)
	defer cancel()
	req, _ := http.NewRequestWithContext(ctx, "PUT", "http://dns/exemptions", bytes.NewReader(b))
	req.Header.Set("Content-Type", "application/json")
	r, e := dnsClient.Do(req)
	if e != nil {
		return e
	}
	defer r.Body.Close()
	if r.StatusCode/100 != 2 {
		return errors.New("DNS did not apply exemptions")
	}
	return nil
}

func publicEndpoint(ip netip.Addr) bool {
	if ip.Is4() {
		return publicIPv4(ip.String())
	}
	// Match the DNS service's IPv6 policy for special-use and documentation ranges.
	if !netip.MustParsePrefix("2000::/3").Contains(ip) {
		return false
	}
	for _, prefix := range []string{"2001::/23", "2001:db8::/32", "2002::/16", "3fff::/20"} {
		if netip.MustParsePrefix(prefix).Contains(ip) {
			return false
		}
	}
	return true
}

func showPeerStats(field string) (string, error) {
	if field == "endpoints" {
		// Optional metadata must fit well within the traffic collector's 3s deadline.
		return timedCommand(500*time.Millisecond, "awg", "show", "awg0", field)
	}
	return command("awg", "show", "awg0", field)
}

func applyPeerEndpoints(list []peer, idx map[string]int, endpoints string) {
	for line := range strings.SplitSeq(endpoints, "\n") {
		f := strings.Fields(line)
		if len(f) != 2 {
			continue
		}
		i, ok := idx[f[0]]
		if !ok || !list[i].Enabled || list[i].Handshake <= 0 {
			continue
		}
		endpoint, err := netip.ParseAddrPort(f[1])
		if err != nil || endpoint.Port() == 0 {
			continue
		}
		ip := endpoint.Addr().Unmap().WithZone("")
		if ip.IsUnspecified() || ip.IsMulticast() || ip == netip.MustParseAddr("255.255.255.255") {
			continue
		}
		list[i].EndpointIP = ip.String()
		list[i].EndpointPublic = publicEndpoint(ip)
	}
}

func collectPeerStats(list []peer, show func(string) (string, error)) (rx, tx uint64, healthy bool) {
	idx := map[string]int{}
	for i, p := range list {
		idx[p.Public] = i
		list[i].Handshake, list[i].EndpointIP, list[i].EndpointPublic = 0, "", false
	}
	transfers, e := show("transfer")
	hs, e2 := show("latest-handshakes")
	for _, line := range strings.Split(transfers, "\n") {
		f := strings.Fields(line)
		if len(f) != 3 {
			continue
		}
		i, ok := idx[f[0]]
		if !ok {
			continue
		}
		list[i].RX, _ = strconv.ParseUint(f[1], 10, 64)
		list[i].TX, _ = strconv.ParseUint(f[2], 10, 64)
		rx += list[i].RX
		tx += list[i].TX
	}
	hasHandshake := false
	for _, line := range strings.Split(hs, "\n") {
		f := strings.Fields(line)
		if len(f) != 2 {
			continue
		}
		i, ok := idx[f[0]]
		if !ok || !list[i].Enabled {
			continue
		}
		if ts, err := strconv.ParseInt(f[1], 10, 64); err == nil && ts > 0 {
			list[i].Handshake = ts
			hasHandshake = true
		}
	}
	if hasHandshake {
		if endpoints, err := show("endpoints"); err == nil {
			applyPeerEndpoints(list, idx, endpoints)
		}
	}
	return rx, tx, e == nil && e2 == nil
}

func (a *agent) stats(w http.ResponseWriter, list []peer) {
	rx, tx, healthy := collectPeerStats(list, showPeerStats)
	c := a.c
	respond(w, 200, object{"clients": list, "host": c.Host, "panelHost": a.installation.Host, "port": c.Port, "healthy": healthy, "rx": rx, "tx": tx, "uptime": int(time.Since(a.started).Seconds()), "version": "3.1", "mtu": c.MTU, "dns": c.DNS, "subnet": c.Subnet})
}
func (a *agent) mutate(old, next []peer, p peer, remove bool) error {
	tx, e := a.s.db.Begin()
	if e != nil {
		return e
	}
	defer tx.Rollback()
	if remove {
		_, e = tx.Exec("DELETE FROM clients WHERE id=?", p.ID)
	} else {
		e = a.s.save(tx, p)
	}
	if e != nil {
		return e
	}
	// Remove stale exceptions before allocating an address to a new peer.
	if !remove && p.Enabled {
		if e = exempt(next); e != nil {
			return e
		}
		e = a.warp.apply(next)
	}
	if e == nil {
		e = syncPeers(a.c, a.keys["private"], next)
	}
	if e == nil {
		e = tx.Commit()
	}
	if e != nil {
		if !remove && p.Enabled {
			if err := a.warp.apply(old); err != nil {
				a.warp.Error = "Повторяем применение политики WARP"
				a.warp.initialized = false
				log.Print("WARNING WARP policy rollback pending")
			}
			if x := exempt(old); x != nil {
				log.Print("WARNING DNS rollback pending")
				go stopForRecovery()
			}
		}
		if x := syncPeers(a.c, a.keys["private"], old); x != nil {
			log.Print("WARNING AWG rollback pending")
			go stopForRecovery()
		}
	} else if remove || !p.Enabled {
		// Revoke before best-effort cleanup. New grants reconcile the whole
		// policy before an IP can be allocated again.
		if err := a.warp.apply(next); err != nil {
			a.warp.Error = "Повторяем очистку политики WARP"
			a.warp.initialized = false
			log.Print("WARNING WARP sync deferred after revocation")
		}
		if err := exempt(next); err != nil {
			log.Print("WARNING DNS sync deferred after revocation")
		}
	}
	return e
}
func stopForRecovery() { time.Sleep(time.Second); os.Exit(1) }
func (a *agent) handle(w http.ResponseWriter, r *http.Request) {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.readNativeName()
	list, e := a.s.all()
	if e != nil {
		failure(w, 500, "Ошибка чтения хранилища")
		return
	}
	if r.URL.Path == "/api/v1/native-admin" {
		if a.native == nil || a.native.dirty {
			failure(w, 503, "Управление через AmneziaVPN недоступно")
			return
		}
		respond(w, 200, object{"config": nativeAdminTemplate(a.c)})
		return
	}
	if r.URL.Path == "/api/v1/status" {
		a.stats(w, list)
		return
	}
	if r.URL.Path == "/api/v1/warp" {
		a.warpRequest(w, r, list)
		return
	}
	if r.URL.Path == "/api/v1/restart" {
		respond(w, 200, object{"ok": true})
		select {
		case a.restart <- struct{}{}:
			loglevel.Infof("AWG device restart requested")
		default:
		}
		return
	}
	id := r.PathValue("id")
	i := -1
	var p peer
	if id != "" {
		for j, x := range list {
			if x.ID == id {
				i = j
				p = x
				break
			}
		}
		if i < 0 {
			failure(w, 404, "Клиент не найден")
			return
		}
	}
	if strings.HasSuffix(r.URL.Path, "/profile") {
		if p.ExternalKey {
			failure(w, 409, "Закрытый ключ клиента хранится в AmneziaVPN")
			return
		}
		cfg, code := profileConfig(a.c, r.Body)
		if code != "" {
			failure(w, 409, code)
			return
		}
		respond(w, 200, profile(cfg, a.keys["public"], p))
		return
	}
	if r.Method == "DELETE" {
		if e := a.mutate(list, append(append([]peer{}, list[:i]...), list[i+1:]...), p, true); e != nil {
			log.Print("ERROR AWG failed to revoke peer access")
			failure(w, 503, "Не удалось отозвать доступ")
			return
		}
	} else {
		if strings.HasSuffix(r.URL.Path, "/rotate") {
			p.rotate()
		} else {
			var v struct {
				Name                  *string
				Enabled, Filter, Warp *bool
			}
			if !decode(w, r, &v) {
				return
			}
			if i < 0 {
				ip, e := allocate(a.c.Subnet, list)
				if e != nil {
					failure(w, 409, e.Error())
					return
				}
				p = peer{ID: token(), IP: ip, Enabled: true, Filter: true, Warp: true}
				p.rotate()
			}
			if v.Name != nil {
				p.Name = strings.TrimSpace(*v.Name)
			}
			if !validName(p.Name) {
				failure(w, 422, "Укажите имя до 64 символов")
				return
			}
			for _, x := range list {
				if x.ID != p.ID && strings.EqualFold(x.Name, p.Name) {
					failure(w, 409, "Имя уже занято")
					return
				}
			}
			if v.Enabled != nil {
				p.Enabled = *v.Enabled
			}
			if v.Filter != nil {
				p.Filter = *v.Filter
			}
			if v.Warp != nil {
				p.Warp = *v.Warp
			}
		}
		next := append([]peer{}, list...)
		if i < 0 {
			next = append(next, p)
		} else {
			next[i] = p
		}
		if e := a.mutate(list, next, p, false); e != nil {
			log.Print("ERROR AWG failed to apply peer changes")
			failure(w, 503, "Не удалось применить изменения")
			return
		}
	}
	if peers, err := a.s.all(); err == nil {
		a.publishNative(peers, false)
	} else if a.native != nil {
		a.native.dirty = true
	}
	// The matched pattern names the operation without including a peer ID.
	loglevel.Infof("AWG peer operation %s", r.Pattern)
	respond(w, 200, p)
}
func agentMain() error {
	b, e := os.ReadFile("/proxy/host")
	if e != nil {
		return e
	}
	k, e := defaultsFile()
	if e != nil {
		return e
	}
	c, e := loadConfig(string(b), k)
	if e != nil {
		return e
	}
	const dbPath = "/state/peers.db"
	s, e := openStore(dbPath, k["master"])
	delete(k, "master")
	if e != nil {
		return e
	}
	defer s.db.Close()
	socket := os.Getenv("AWG_PORT_SOCKET")
	requested, e := configuredPort()
	if e != nil {
		return e
	}
	if socket == "" {
		// Older Compose publishes the explicit or legacy port via Docker.
		requested = c.Port
	}
	if socket != "" && requested != 0 {
		// Reject an occupied manual override before replacing the stored port.
		if _, e = portbind.Reserve(socket, requested); e != nil {
			return e
		}
	}
	c.Port, e = s.selectPort(requested, func() (int, error) {
		return portbind.Reserve(socket, 0)
	})
	if e != nil {
		return fmt.Errorf("select UDP port: %w", e)
	}
	peers, e := s.all()
	if e != nil {
		return e
	}
	pfx := netip.MustParsePrefix(c.Subnet)
	for _, p := range peers {
		ip, err := netip.ParseAddr(p.IP)
		if err != nil || !pfx.Contains(ip) {
			return errors.New("subnet excludes existing peer")
		}
	}
	if e = networkReady(peers); e != nil {
		return e
	}
	a := &agent{c: c, installation: c, keys: k, s: s, restart: make(chan struct{}, 1)}
	if socket != "" && requested == 0 {
		a.probePort = func(port int, reserve bool) error {
			if !reserve {
				return portbind.Probe(socket, port)
			}
			_, err := portbind.Reserve(socket, port)
			return err
		}
	}
	if err := a.loadRestoredServer(); err != nil {
		return err
	}
	for {
		if err := a.serveDevice(); err != nil {
			return err
		}
	}
}

func networkReady(peers []peer) error {
	var err error
	for attempt := 0; attempt < 80; attempt++ {
		if err = exempt(peers); err == nil {
			return nil
		}
		time.Sleep(250 * time.Millisecond)
	}
	return fmt.Errorf("DNS not ready: %w", err)
}

func (a *agent) serveDevice() error {
	peers, e := a.s.all()
	if e != nil {
		return e
	}
	c, k := a.c, a.keys
	if socket := os.Getenv("AWG_PORT_SOCKET"); socket != "" {
		if _, err := portbind.Reserve(socket, c.Port); err != nil {
			return fmt.Errorf("cannot reserve UDP port %d: %w", c.Port, err)
		}
	}
	proc := awgProcess(c.Port)
	if err := proc.Start(); err != nil {
		return err
	}
	done := make(chan error, 2)
	go func() { done <- proc.Wait() }()
	defer proc.Process.Kill()
	for i := 0; i < 80; i++ {
		if _, e = command("awg", "show", "awg0", "public-key"); e == nil {
			break
		}
		time.Sleep(100 * time.Millisecond)
	}
	if e != nil {
		return e
	}
	if e = network(c); e != nil {
		return e
	}
	a.warp = warpManager{warpStatus: warpStatus{Active: "direct"}}
	if e = a.s.db.QueryRow("SELECT enabled,consent FROM warp_settings WHERE id=1").Scan(&a.warp.Enabled, &a.warp.Consent); e != nil {
		return e
	}
	if e = a.refreshWarp(peers); e != nil {
		log.Print("ERROR WARP policy initialization failed, retrying")
	}
	monitorCtx, cancelMonitor := context.WithCancel(context.Background())
	stopped := make(chan struct{})
	go a.monitorWarp(monitorCtx, stopped)
	defer func() { cancelMonitor(); <-stopped }()
	if e = syncPeers(c, k["private"], peers); e != nil {
		return e
	}
	a.native, e = newNativeBridge(nativeRoot)
	if e != nil {
		return e
	}
	// Import a completed clientsTable upload even if the previous process
	// exited before the next polling tick. Never replay a pending syncconf.
	a.readNativeName()
	peers, e = a.s.all()
	if e != nil {
		return e
	}
	if e = a.native.publish(a.c, a.keys["public"], peers, true); e != nil {
		return e
	}
	nativeStopped := make(chan struct{})
	go a.monitorNative(monitorCtx, nativeStopped)
	defer func() { cancelMonitor(); <-nativeStopped }()
	a.started = time.Now()
	metrics, err := serveMetrics(a)
	if err != nil {
		return err
	}
	defer metrics.Close()
	mux := http.NewServeMux()
	a.registerConfigBackup(mux)
	mux.HandleFunc("POST /native-sync", a.nativeSync)
	mux.HandleFunc("GET /relay-target", func(w http.ResponseWriter, _ *http.Request) {
		a.mu.Lock()
		defer a.mu.Unlock()
		respond(w, 200, relayTarget{Host: a.c.Host, Port: a.c.Port, Legacy: a.c.Cascade != "" || a.c.CascadePort != 0})
	})
	for _, path := range agentRoutes {
		mux.HandleFunc(path, a.handle)
	}
	mux.HandleFunc("GET /health", func(w http.ResponseWriter, r *http.Request) {
		if _, e := command("awg", "show", "awg0", "listen-port"); e != nil || !dnsReady(r.Context()) {
			w.WriteHeader(503)
		}
	})
	os.Remove(sockAgent)
	l, e := net.Listen("unix", sockAgent)
	if e != nil {
		return e
	}
	defer l.Close()
	if e = os.Chown(filepath.Clean(sockAgent), 0, 10001); e != nil {
		return e
	}
	if e = os.Chmod(sockAgent, 0660); e != nil {
		return e
	}
	server := &http.Server{Handler: mux, ReadHeaderTimeout: 5 * time.Second}
	go func() { done <- server.Serve(l) }()
	loglevel.Infof("AWG agent ready on UDP port %d", c.Port)
	select {
	case err := <-done:
		return fmt.Errorf("agent stopped: %v", err)
	case <-a.restart:
		ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
		defer cancel()
		if e = server.Shutdown(ctx); e != nil {
			return e
		}
		if e = proc.Process.Signal(os.Interrupt); e != nil {
			return e
		}
		for i := 0; i < 2; i++ {
			select {
			case <-done:
			case <-ctx.Done():
				return ctx.Err()
			}
		}
		return nil
	}
}
