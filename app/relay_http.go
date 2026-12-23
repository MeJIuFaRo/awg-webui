package main

import (
	"context"
	"encoding/hex"
	"encoding/json"
	"io"
	"net/http"
	"strings"
	"time"
)

type relayAccess struct {
	Username string `json:"username"`
	relayCredentials
}

type relayCreate struct {
	relayAccess
	Name        string `json:"name"`
	SSHHost     string `json:"sshHost"`
	SSHPort     int    `json:"sshPort"`
	Fingerprint string `json:"fingerprint"`
	Endpoint    string `json:"endpoint"`
	Port        *int   `json:"port,omitempty"`
	TargetIP    string `json:"targetIP"`
	TargetPort  int    `json:"targetPort"`
}

func (s *webServer) registerRelays(mux *http.ServeMux) {
	mux.HandleFunc("GET /api/v1/relay-options", s.relays.list)
	mux.HandleFunc("GET /api/v1/relays", s.relays.list)
	mux.HandleFunc("POST /api/v1/relays/fingerprint", s.relayAction)
	mux.HandleFunc("POST /api/v1/relays", s.relayAction)
	for _, action := range []string{"apply", "check", "remove", "forget"} {
		mux.HandleFunc("POST /api/v1/relays/{id}/"+action, s.relayAction)
	}
}

func (m *relayManager) list(w http.ResponseWriter, r *http.Request) {
	target, err := m.target(r.Context())
	if err != nil {
		failure(w, 503, "relay_unavailable")
		return
	}
	list, err := m.load()
	if err != nil {
		failure(w, 500, "relay_storage")
		return
	}
	if r.Pattern == "GET /api/v1/relay-options" {
		options := []object{}
		for _, e := range list {
			if e.State == "active" && e.TargetPort == target.Port {
				options = append(options, object{"id": e.ID, "name": e.Name, "endpoint": e.Endpoint, "port": e.Port})
			}
		}
		respond(w, 200, object{"relays": options, "legacy": target.Legacy})
		return
	}
	host := target.Host
	if !relayHost(host) {
		host = ""
	}
	ip := host
	if !relayIPv4(ip) {
		ip = ""
	}
	respond(w, 200, object{"relays": list, "targetHost": host, "targetIP": ip, "targetPort": target.Port})
}

func relayDecode(w http.ResponseWriter, r *http.Request, dest any) bool {
	d := json.NewDecoder(http.MaxBytesReader(w, r.Body, 64<<10))
	d.DisallowUnknownFields()
	if d.Decode(dest) != nil || d.Decode(&struct{}{}) != io.EOF {
		failure(w, 400, "relay_invalid")
		return false
	}
	return true
}

func (s *webServer) relayAction(w http.ResponseWriter, r *http.Request) {
	// The panel normally terminates TLS in the local Caddy process.
	if !s.combinedTLS && r.TLS == nil {
		failure(w, 403, "relay_unavailable")
		return
	}
	m := s.relays
	if !m.mu.TryLock() {
		failure(w, 409, "relay_busy")
		return
	}
	defer m.mu.Unlock()
	if r.Pattern == "POST /api/v1/relays/fingerprint" {
		var input struct {
			SSHHost string `json:"sshHost"`
			SSHPort int    `json:"sshPort"`
		}
		if !relayDecode(w, r, &input) {
			return
		}
		if !s.attempt("relay-fingerprint:" + currentAccount(r).ID) {
			failure(w, 429, "relay_busy")
			return
		}
		fp, code := m.probe(r.Context(), strings.ToLower(strings.TrimSpace(input.SSHHost)), input.SSHPort)
		if code != "" {
			failure(w, 400, code)
			return
		}
		respond(w, 200, object{"fingerprint": fp})
		return
	}
	var create relayCreate
	var access relayAccess
	action := "create"
	if r.Pattern == "POST /api/v1/relays" {
		if !relayDecode(w, r, &create) {
			return
		}
		access = create.relayAccess
	} else {
		action = r.Pattern[strings.LastIndexByte(r.Pattern, '/')+1:]
		if !relayDecode(w, r, &access) {
			return
		}
	}
	// A password reset may have invalidated the session while reading the body.
	if !s.liveAdministrator(w, r) {
		return
	}
	if action != "forget" {
		if len(access.PrivateKey) > 32<<10 || len(access.Password) > 1024 ||
			len(access.Passphrase) > 1024 || len(access.SudoPassword) > 255 {
			failure(w, 400, "relay_invalid_credentials")
			return
		}
		if !s.attempt("relay-ssh:" + currentAccount(r).ID) {
			failure(w, 429, "relay_busy")
			return
		}
	}
	ctx, cancel := context.WithTimeout(r.Context(), 105*time.Second)
	defer cancel()
	result, code := m.change(ctx, action, r.PathValue("id"), create, access)
	if code != "" {
		failure(w, 409, code)
		return
	}
	respond(w, 200, result)
}

// Called with the operation lock held. A saved pending entry lets the admin
// reconcile an interrupted remote operation using the same ownership ID.
func (m *relayManager) change(ctx context.Context, action, id string, input relayCreate, access relayAccess) (object, string) {
	list, err := m.load()
	if err != nil {
		return nil, "relay_storage"
	}
	adding := action == "create"
	var target relayTarget
	if adding || action == "apply" {
		target, err = m.target(ctx)
		if err != nil {
			return nil, "relay_unavailable"
		}
	}
	index := -1
	if adding {
		if len(list) >= relayLimit {
			return nil, "relay_limit"
		}
		if input.TargetPort != 0 && input.TargetPort != target.Port {
			return nil, "relay_target_changed"
		}
		entry := relayEntry{
			ID: hex.EncodeToString(randomBytes(16)), Name: strings.TrimSpace(input.Name),
			SSHHost: strings.ToLower(strings.TrimSpace(input.SSHHost)), SSHPort: input.SSHPort,
			Username: strings.TrimSpace(access.Username), Fingerprint: input.Fingerprint,
			Endpoint: strings.ToLower(strings.TrimSpace(input.Endpoint)),
			TargetIP: strings.ToLower(strings.TrimSpace(input.TargetIP)), TargetPort: target.Port, State: "pending",
		}
		if input.Port != nil {
			if !validRelayPort(*input.Port) {
				return nil, "relay_invalid"
			}
			entry.Port = *input.Port
		}
		// Pin the destination once. Checks, retries and removal must refer to
		// the original DNAT rule even if the DNS records subsequently change.
		if !relayIPv4(entry.TargetIP) {
			entry.TargetHost = strings.TrimSuffix(entry.TargetIP, ".")
			if !relayHost(entry.TargetHost) || relayIPv4(entry.TargetHost) {
				return nil, "relay_invalid"
			}
			ip, ok := lookupRelayIPv4(ctx, entry.TargetHost, m.lookup)
			if !ok {
				return nil, "relay_target_dns"
			}
			entry.TargetIP = ip
		}
		if !entry.valid() {
			return nil, "relay_invalid"
		}
		for _, e := range list {
			if strings.EqualFold(e.Name, entry.Name) || (entry.Port != 0 && e.Port == entry.Port && e.sharesAddress(entry)) {
				return nil, "relay_duplicate"
			}
		}
		index = len(list)
		list = append(list, entry)
		action = "apply"
	} else {
		for i, entry := range list {
			if entry.ID == id {
				index = i
				break
			}
		}
		if index < 0 {
			return nil, "relay_not_found"
		}
		if action == "forget" {
			if m.save(append(list[:index], list[index+1:]...)) != nil {
				return nil, "relay_storage"
			}
			return object{"state": "forgotten"}, ""
		}
		if action == "apply" && list[index].TargetPort != target.Port {
			return nil, "relay_target_changed"
		}
	}
	entry := list[index]
	if access.Username != "" {
		entry.Username = strings.TrimSpace(access.Username)
		if !relayLogin.MatchString(entry.Username) {
			return nil, "relay_invalid"
		}
	}
	if adding && m.save(list) != nil {
		return nil, "relay_storage"
	}
	// Reserve known ports even if an older rule is currently inactive. The
	// remote host checks its own sockets and forwarding rules under its lock.
	var reserved []int
	if entry.Port == 0 && action == "apply" {
		for _, other := range list {
			if other.Port != 0 && entry.sharesAddress(other) {
				reserved = append(reserved, other.Port)
			}
		}
	}
	reply, code := m.execute(ctx, action, entry, access.relayCredentials, reserved)
	if code != "" {
		// If we lost contact after dispatch the rules may still be active.
		uncertain := code == "relay_ssh_timeout" || code == "relay_remote_error" || code == "relay_rollback_failed"
		if adding && !uncertain {
			list = list[:index]
		} else if !adding && uncertain && action != "check" {
			list[index].State = "pending"
		} else {
			return nil, code
		}
		if m.save(list) != nil {
			return nil, "relay_storage"
		}
		return nil, code
	}
	state := reply.state
	if reply.port != 0 {
		for _, other := range list {
			if other.ID != entry.ID && other.Port == reply.port && entry.sharesAddress(other) {
				return nil, "relay_conflict"
			}
		}
		entry.Port = reply.port
	}
	switch {
	case action == "remove" && (state == "removed" || state == "missing"):
		list = append(list[:index], list[index+1:]...)
		state = "removed"
	case state == "active" && validRelayPort(entry.Port) && (action == "check" || action == "apply"):
		entry.State = "active"
		list[index] = entry
	case action == "check" && (state == "inactive" || state == "missing"):
		list[index].State = "pending"
		list[index].Port = entry.Port
	default:
		return nil, "relay_remote_error"
	}
	if m.save(list) != nil {
		return nil, "relay_storage"
	}
	if adding {
		return object{"relay": entry}, ""
	}
	return object{"state": state, "port": entry.Port}, ""
}
