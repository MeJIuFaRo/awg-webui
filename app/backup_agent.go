package main

import (
	"crypto/ecdh"
	"database/sql"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"net/http"
	"net/netip"
	"regexp"
	"strconv"
)

// These are the only wire types that expose VPN private keys. They are
// served to the web process over its private socket, never by /status.
type serverRecord struct {
	Config  config `json:"config"`
	Private string `json:"privateKey"`
	Public  string `json:"publicKey"`
}

type clientRecord struct {
	ID           string `json:"id"`
	Name         string `json:"name"`
	IP           string `json:"ip"`
	Enabled      bool   `json:"enabled"`
	Filter       bool   `json:"filter"`
	Warp         bool   `json:"warp"`
	Private      string `json:"privateKey"`
	Public       string `json:"publicKey"`
	PSK          string `json:"presharedKey"`
	ExternalKey  bool   `json:"externalKey,omitempty"`
	AdminProfile bool   `json:"adminProfile,omitempty"`
}

type vpnRecord struct {
	Server      serverRecord   `json:"server"`
	Clients     []clientRecord `json:"clients"`
	WarpEnabled bool           `json:"warpEnabled"`
}

type vpnSummary struct {
	WarpEnabled      bool   `json:"warpEnabled"`
	Host             string `json:"host"`
	Port             int    `json:"port"`
	Clients          int    `json:"clients"`
	WarpNeedsConsent bool   `json:"warpNeedsConsent"`
}

func (a *agent) vpnRecord(peers []peer) vpnRecord {
	data := vpnRecord{Server: serverRecord{a.c, a.keys["private"], a.keys["public"]}, Clients: make([]clientRecord, len(peers)), WarpEnabled: a.warp.Enabled}
	for i, p := range peers {
		data.Clients[i] = clientRecord{p.ID, p.Name, p.IP, p.Enabled, p.Filter, p.Warp, p.Private, p.Public, p.PSK, p.ExternalKey, p.AdminProfile}
	}
	return data
}

func decodeKey(s string) ([]byte, bool) {
	data, err := base64.StdEncoding.DecodeString(s)
	return data, err == nil && len(data) == 32 && base64.StdEncoding.EncodeToString(data) == s && string(data) != string(make([]byte, 32))
}

func profileValues(c config) map[string]string {
	values := map[string]string{"AWG_SUBNET": c.Subnet, "AWG_DNS": c.DNS, "AWG_ALLOWED_IPS": c.Allowed,
		"AWG_PERSISTENT_KEEPALIVE": c.Keepalive, "AWG_CASCADE_ENDPOINT": c.Cascade, "AWG_PORT": strconv.Itoa(c.Port),
		"AWG_MTU": strconv.Itoa(c.MTU), "AWG_HEADER_PROTECTION": "off"}
	if c.CascadePort != 0 {
		values["AWG_CASCADE_PORT"] = strconv.Itoa(c.CascadePort)
	}
	if c.Params["HeaderProtectionKey"] != "" {
		values["AWG_HEADER_PROTECTION"] = "on"
	}
	for _, f := range common {
		values["AWG_"+f.key] = c.Params[f.name]
	}
	for i := 1; i <= 5; i++ {
		key := "I" + strconv.Itoa(i)
		values["AWG_"+key] = c.Params[key]
	}
	return values
}

func validateServer(server serverRecord) error {
	c := server.Config
	if !validStoredVPNPort(c.Port) {
		return fmt.Errorf("недопустимый UDP-порт AWG в архиве: %d", c.Port)
	}
	if c.Params == nil {
		return errors.New("в архиве нет параметров AWG")
	}
	for _, name := range []string{"Jc", "Jmin", "Jmax", "S1", "S2", "S3", "S4", "H1", "H2", "H3", "H4"} {
		if c.Params[name] == "" {
			return errors.New("неполные параметры AWG")
		}
	}
	priv, ok := decodeKey(server.Private)
	if !ok {
		return errors.New("повреждён ключ сервера")
	}
	key, err := ecdh.X25519().NewPrivateKey(priv)
	if err != nil || base64.StdEncoding.EncodeToString(key.PublicKey().Bytes()) != server.Public {
		return errors.New("ключи сервера не совпадают")
	}
	if header, ok := c.Params["HeaderProtectionKey"]; ok {
		if _, ok := decodeKey(header); !ok {
			return errors.New("повреждён ключ защиты заголовков")
		}
	}
	vals := profileValues(c)
	parsed, err := parseConfig(c.Host, c.Params, func(k, d string) string {
		if v, ok := vals[k]; ok {
			return v
		}
		return d
	})
	if err != nil || parsed.Allowed != c.Allowed || parsed.Cascade != c.Cascade || !maps.Equal(c.Params, parsed.Params) {
		return errors.New("недопустимые параметры сервера AWG")
	}
	return nil
}

var archiveID = regexp.MustCompile(`^[a-zA-Z0-9_-]{1,128}$`)

func (data *vpnRecord) validate(live config) ([]peer, error) {
	if err := validateServer(data.Server); err != nil {
		return nil, err
	}
	c := data.Server.Config
	// The DNS IP and firewall policy still depend on the installation.
	if c.DNS != live.DNS || c.Subnet != live.Subnet {
		return nil, errors.New("для восстановления сначала согласуйте AWG_DNS и AWG_SUBNET в Docker Compose с архивом")
	}
	subnet := netip.MustParsePrefix(c.Subnet)
	if data.Clients == nil || len(data.Clients) > (1<<(32-subnet.Bits()))-2 {
		return nil, errors.New("неверное количество клиентов")
	}
	seen := map[string]bool{"key/" + data.Server.Public: true}
	peers := make([]peer, 0, len(data.Clients))
	for i, r := range data.Clients {
		ip, err := netip.ParseAddr(r.IP)
		if err != nil || !subnet.Contains(ip) || ip == subnet.Addr() || !subnet.Contains(ip.Next()) || !archiveID.MatchString(r.ID) || !validName(r.Name) || r.AdminProfile && !r.ExternalKey || !validClientKeys(r.Private, r.Public, r.PSK, r.ExternalKey) {
			return nil, fmt.Errorf("некорректная запись клиента №%d", i+1)
		}
		for _, v := range []string{"id/" + r.ID, "ip/" + r.IP, "name/" + foldedAccountName(r.Name), "key/" + r.Public} {
			if seen[v] {
				return nil, fmt.Errorf("повтор данных клиента №%d", i+1)
			}
			seen[v] = true
		}
		peers = append(peers, peer{ID: r.ID, Name: r.Name, IP: r.IP, Enabled: r.Enabled, Filter: r.Filter, Warp: r.Warp, Private: r.Private, Public: r.Public, PSK: r.PSK, ExternalKey: r.ExternalKey, AdminProfile: r.AdminProfile})
	}
	return peers, nil
}

func (a *agent) validateRestorePort(port int, apply bool) error {
	if port == a.c.Port {
		return nil
	}
	if a.probePort == nil {
		return fmt.Errorf("UDP-порт в архиве %d, текущий порт %d. Укажите AWG_PORT=%d в Docker Compose и запустите панель заново", port, a.c.Port, port)
	}
	if port < 1024 {
		return fmt.Errorf("для автоматической смены нужен UDP-порт из диапазона 1024–65535, кроме 1053. Порт в архиве %d", port)
	}
	if err := a.probePort(port, apply); err != nil {
		return fmt.Errorf("UDP-порт %d из архива недоступен: %w", port, err)
	}
	return nil
}

// A restore is stored together with its clients. The identity volume
// retains the installation defaults.
type serverOverride struct {
	Server serverRecord
	Base   config
}

func (a *agent) loadRestoredServer() error {
	if _, err := a.s.db.Exec("CREATE TABLE IF NOT EXISTS restored_server (id INTEGER PRIMARY KEY CHECK(id=1), data TEXT NOT NULL)"); err != nil {
		return err
	}
	var raw string
	err := a.s.db.QueryRow("SELECT data FROM restored_server WHERE id=1").Scan(&raw)
	if errors.Is(err, sql.ErrNoRows) {
		return nil
	}
	if err != nil {
		return err
	}
	var override serverOverride
	if json.Unmarshal([]byte(raw), &override) != nil || validateServer(override.Server) != nil {
		return errors.New("corrupt server settings")
	}
	next := override.Server.Config
	local := a.installation
	// Keep future explicit Compose changes effective, including SERVER_HOST.
	if local.Host != override.Base.Host {
		next.Host = local.Host
	}
	next.Subnet, next.DNS, next.Port = local.Subnet, local.DNS, local.Port
	if local.MTU != override.Base.MTU {
		next.MTU = local.MTU
	}
	if local.Allowed != override.Base.Allowed {
		next.Allowed = local.Allowed
	}
	if local.Keepalive != override.Base.Keepalive {
		next.Keepalive = local.Keepalive
	}
	if local.Cascade != override.Base.Cascade {
		next.Cascade = local.Cascade
	}
	if local.CascadePort != override.Base.CascadePort {
		next.CascadePort = local.CascadePort
	}
	for k, v := range override.Base.Params {
		if local.Params[k] != v {
			delete(next.Params, k)
		}
	}
	for k, v := range local.Params {
		if override.Base.Params[k] != v {
			next.Params[k] = v
		}
	}
	override.Server.Config = next
	if err := validateServer(override.Server); err != nil {
		return err
	}
	override.Base = local
	encoded, err := json.Marshal(override)
	if err != nil {
		return err
	}
	if string(encoded) != raw {
		if _, err = a.s.db.Exec("UPDATE restored_server SET data=? WHERE id=1", string(encoded)); err != nil {
			return err
		}
	}
	a.c = next
	a.keys["private"], a.keys["public"] = override.Server.Private, override.Server.Public
	return nil
}

func (a *agent) saveVPN(tx *sql.Tx, data vpnRecord, peers []peer) error {
	raw, err := json.Marshal(serverOverride{data.Server, a.installation})
	if err != nil {
		return err
	}
	if _, err = tx.Exec("INSERT OR REPLACE INTO restored_server(id,data) VALUES(1,?)", string(raw)); err != nil {
		return err
	}
	if err = saveVPNPort(tx, data.Server.Config.Port); err != nil {
		return err
	}
	if _, err = tx.Exec("DELETE FROM clients; DELETE FROM warp_exempt;"); err != nil {
		return err
	}
	for _, p := range peers {
		if err = a.s.save(tx, p); err != nil {
			return err
		}
	}
	_, err = tx.Exec("UPDATE warp_settings SET enabled=?,consent=? WHERE id=1", data.WarpEnabled, a.warp.Consent)
	return err
}

func (a *agent) activateVPN(data vpnRecord, peers []peer) error {
	if err := exempt(peers); err != nil {
		return err
	}
	a.warp.Enabled = data.WarpEnabled
	if err := a.refreshWarp(peers); err != nil {
		return err
	}
	c := data.Server.Config
	if _, err := command("ip", "link", "set", "dev", "awg0", "mtu", strconv.Itoa(c.MTU)); err != nil {
		return err
	}
	return syncPeers(c, data.Server.Private, peers)
}

func (a *agent) replaceVPN(data vpnRecord, peers []peer, apply func(vpnRecord, []peer) error) error {
	old, err := a.s.all()
	if err != nil {
		return err
	}
	previous := a.vpnRecord(old)
	tx, err := a.s.db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if err = a.saveVPN(tx, data, peers); err != nil {
		return err
	}
	if err = apply(data, peers); err == nil {
		err = tx.Commit()
	}
	if err != nil {
		if rollback := apply(previous, old); rollback != nil {
			go stopForRecovery()
		}
		return err
	}
	a.c = data.Server.Config
	a.keys["private"], a.keys["public"] = data.Server.Private, data.Server.Public
	a.publishNative(peers, true)
	return nil
}

// Bound the number of records while decoding, even if a small input contains
// millions of empty objects. Missing switches must not silently disable peers.
func readVPN(r io.Reader) (vpnRecord, error) {
	var data vpnRecord
	dec := json.NewDecoder(r)
	dec.DisallowUnknownFields()
	if t, err := dec.Token(); err != nil || t != json.Delim('{') {
		return data, errArchive
	}
	fields := map[string]bool{}
	for dec.More() {
		field, err := dec.Token()
		name, _ := field.(string)
		if err != nil || fields[name] {
			return data, errArchive
		}
		fields[name] = true
		switch name {
		case "server":
			var raw json.RawMessage
			if dec.Decode(&raw) != nil || len(raw) > 128<<10 {
				return data, errArchive
			}
			var params json.RawMessage
			if err := decodeAccountBackupObject(raw, map[string]any{"config": &params, "privateKey": &data.Server.Private, "publicKey": &data.Server.Public}); err != nil {
				return data, errArchive
			}
			c := &data.Server.Config
			if err := decodeAccountBackupObject(params, map[string]any{"Host": &c.Host, "Subnet": &c.Subnet, "DNS": &c.DNS, "Allowed": &c.Allowed, "Keepalive": &c.Keepalive, "Cascade": &c.Cascade, "Port": &c.Port, "MTU": &c.MTU, "CascadePort": &c.CascadePort, "Params": &c.Params}); err != nil {
				return data, errArchive
			}
		case "warpEnabled":
			var value *bool
			if dec.Decode(&value) != nil || value == nil {
				return data, errArchive
			}
			data.WarpEnabled = *value
		case "clients":
			if t, err := dec.Token(); err != nil || t != json.Delim('[') {
				return data, errArchive
			}
			data.Clients = []clientRecord{}
			for dec.More() {
				var raw json.RawMessage
				if len(data.Clients) >= 65534 || dec.Decode(&raw) != nil || len(raw) > 4096 {
					return data, errArchive
				}
				var c clientRecord
				var enabled, filter, warp *bool
				err := decodeAccountBackupObject(raw, map[string]any{"id": &c.ID, "name": &c.Name, "ip": &c.IP, "privateKey": &c.Private, "publicKey": &c.Public, "presharedKey": &c.PSK, "enabled": &enabled, "filter": &filter, "warp": &warp, "externalKey": &c.ExternalKey, "adminProfile": &c.AdminProfile}, "externalKey", "adminProfile")
				if err != nil || enabled == nil || filter == nil || warp == nil {
					return data, errArchive
				}
				c.Enabled, c.Filter, c.Warp = *enabled, *filter, *warp
				data.Clients = append(data.Clients, c)
			}
			if t, err := dec.Token(); err != nil || t != json.Delim(']') {
				return data, errArchive
			}
		default:
			return data, errArchive
		}
	}
	if t, err := dec.Token(); err != nil || t != json.Delim('}') || len(fields) != 3 || dec.Decode(new(any)) != io.EOF {
		return data, errArchive
	}
	return data, nil
}

func (a *agent) registerConfigBackup(mux *http.ServeMux) {
	for _, action := range []string{"freeze", "thaw"} {
		mux.HandleFunc("POST /backup/"+action, func(w http.ResponseWriter, _ *http.Request) {
			a.mu.Lock()
			defer a.mu.Unlock()
			if a.native == nil {
				w.WriteHeader(http.StatusServiceUnavailable)
				return
			}
			guard := backupServices{guardDir: a.native.dir}
			var err error
			if action == "freeze" {
				a.readNativeName()
				err = guard.markRestore()
			} else if restoreInProgress(a.native.dir) {
				// Discard any uploads attempted while the guard was held.
				var peers []peer
				if peers, err = a.s.all(); err == nil {
					err = a.native.publish(a.c, a.keys["public"], peers, true)
				}
				if err == nil {
					err = guard.clearRestoreMarker()
				}
			}
			if err != nil {
				w.WriteHeader(http.StatusServiceUnavailable)
				return
			}
			w.WriteHeader(http.StatusNoContent)
		})
	}
	mux.HandleFunc("GET /backup", func(w http.ResponseWriter, r *http.Request) {
		a.mu.Lock()
		a.readNativeName()
		peers, err := a.s.all()
		data := a.vpnRecord(peers)
		a.mu.Unlock()
		if err != nil {
			failure(w, 500, "Не удалось получить клиентов")
			return
		}
		respond(w, 200, data)
	})
	handle := func(apply bool) http.HandlerFunc {
		return func(w http.ResponseWriter, r *http.Request) {
			data, err := readVPN(http.MaxBytesReader(w, r.Body, maxVPNBytes))
			if err != nil {
				failure(w, 400, "Повреждена конфигурация VPN")
				return
			}
			a.mu.Lock()
			defer a.mu.Unlock()
			peers, err := data.validate(a.c)
			if err != nil {
				failure(w, 400, err.Error())
				return
			}
			if err = a.validateRestorePort(data.Server.Config.Port, apply); err != nil {
				failure(w, 400, err.Error())
				return
			}
			summary := vpnSummary{Host: data.Server.Config.Host, Port: data.Server.Config.Port, Clients: len(peers), WarpEnabled: data.WarpEnabled, WarpNeedsConsent: data.WarpEnabled && !a.warp.Consent}
			if apply {
				if r.Header.Get("X-Restore-Host") != "true" {
					data.Server.Config.Host = a.c.Host
					data.Server.Config.Cascade = a.c.Cascade
					data.Server.Config.CascadePort = a.c.CascadePort
				}
				// Credentials and consent never come from the uploaded file.
				consent := a.warp.Consent
				if summary.WarpNeedsConsent {
					if r.Header.Get("X-Accept-Warp") != "true" {
						failure(w, 400, "Подтвердите условия Cloudflare для включения WARP")
						return
					}
					a.warp.Consent = true
				}
				if err = a.replaceVPN(data, peers, a.activateVPN); err != nil {
					a.warp.Consent = consent
					failure(w, 500, "Не удалось применить конфигурацию VPN")
					return
				}
			}
			respond(w, 200, summary)
		}
	}
	mux.HandleFunc("POST /backup/validate", handle(false))
	mux.HandleFunc("POST /backup/restore", handle(true))
}
