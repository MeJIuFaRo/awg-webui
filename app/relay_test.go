package main

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"net/http"
	"net/netip"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func testRelayInput() relayCreate {
	port := 62000
	return relayCreate{
		relayAccess: relayAccess{Username: "operator", relayCredentials: relayCredentials{Auth: "password", Password: "only-in-memory"}},
		Name:        "Office", SSHHost: "ssh.example.org", SSHPort: 22,
		Endpoint: "relay.example.org", Port: &port, TargetIP: "10.10.1.2", TargetPort: 40123,
		Fingerprint: "SHA256:" + base64.RawStdEncoding.EncodeToString(make([]byte, 32)),
	}
}

func TestRelayHTTP(t *testing.T) {
	dir := seedLegacyHTTPAccount(t, accountHTTPLegacyPassword)
	s := newWebServer(dir)
	s.updates.runDir = t.TempDir()
	m := s.relays
	input := testRelayInput()
	target := relayTarget{Port: input.TargetPort, Host: input.TargetIP}
	m.target = func(context.Context) (relayTarget, error) { return target, nil }
	m.probe = func(_ context.Context, host string, port int) (string, string) {
		if host != input.SSHHost || port != 22 {
			t.Fatal("wrong host")
		}
		return input.Fingerprint, ""
	}
	var calls []string
	m.execute = func(_ context.Context, action string, item relayEntry, auth relayCredentials, reserved []int) (relayReply, string) {
		calls = append(calls, action)
		if item.Fingerprint != input.Fingerprint || auth.Password != input.Password || item.TargetPort != input.TargetPort {
			t.Fatal("missing host pin, destination or credentials")
		}
		if item.Port != *input.Port || len(reserved) != 0 {
			t.Fatal("manual port changed")
		}
		if action == "remove" {
			return relayReply{state: "removed"}, ""
		}
		return relayReply{state: "active"}, ""
	}
	anon := accountHTTPClient{handler: s.handler()}
	const root = "/api/v1/relays"
	anon.call(t, "GET", root, nil, 401)
	admin, _ := anon.login(t, "admin", accountHTTPLegacyPassword, administrator)
	for _, host := range []string{"vpn.example.org", "8.8.8.8", input.TargetIP} {
		target.Host = host
		var defaults struct {
			Relays     []relayEntry
			TargetHost string
			TargetIP   string
			TargetPort int
		}
		decodeAccountHTTPResponse(t, admin.call(t, "GET", root, nil, 200), &defaults)
		if defaults.TargetHost != host || defaults.TargetPort != input.TargetPort || len(defaults.Relays) != 0 ||
			(relayIPv4(host) && defaults.TargetIP != host) || (!relayIPv4(host) && defaults.TargetIP != "") {
			t.Fatalf("unexpected defaults for %q: %+v", host, defaults)
		}
	}
	admin.create(t, "reader", "moderator-password", moderator)
	reader, _ := anon.login(t, "reader", "moderator-password", moderator)
	reader.call(t, "GET", root, nil, 403)
	for _, path := range []string{"", "/fingerprint", "/test/apply", "/test/remove", "/test/check", "/test/forget"} {
		reader.call(t, "POST", root+path, input, 403)
	}
	insecure := admin.request(t, "POST", root, input)
	insecure.TLS = nil
	if admin.serve(insecure).Code != http.StatusForbidden {
		t.Fatal("accepted credentials in clear text")
	}
	admin.call(t, "POST", root+"/fingerprint", object{"sshHost": input.SSHHost, "sshPort": 22}, 200)
	admin.call(t, "POST", root+"/fingerprint", input, 400)
	response := admin.call(t, "POST", root, input, 200)
	var result struct {
		Relay relayEntry `json:"relay"`
	}
	decodeAccountHTTPResponse(t, response, &result)
	if !result.Relay.valid() || result.Relay.State != "active" {
		t.Fatal("not active")
	}
	admin.call(t, "POST", root, input, 409)
	metadata, err := os.ReadFile(filepath.Join(dir, relayFile))
	if err != nil {
		t.Fatal(err)
	}
	for _, data := range [][]byte{metadata, response.Body.Bytes(), admin.call(t, "GET", root, nil, 200).Body.Bytes()} {
		if bytes.Contains(data, []byte(input.Password)) || bytes.Contains(data, []byte("privateKey")) {
			t.Fatal("credential leaked")
		}
	}
	options := reader.call(t, "GET", "/api/v1/relay-options", nil, 200).Body.String()
	if !strings.Contains(options, input.Endpoint) || strings.Contains(options, input.SSHHost) ||
		strings.Contains(options, input.Username) || strings.Contains(options, input.TargetIP) {
		t.Fatal("moderator options expose private metadata or omit endpoint")
	}
	list, err := newRelayManager(dir).load()
	if err != nil || len(list) != 1 || list[0] != result.Relay {
		t.Fatal("bad persisted record")
	}
	path := root + "/" + result.Relay.ID
	admin.call(t, "POST", path+"/check", input.relayAccess, 200)
	target.Port++
	options = reader.call(t, "GET", "/api/v1/relay-options", nil, 200).Body.String()
	if strings.Contains(options, input.Endpoint) {
		t.Fatal("offered stale port")
	}
	admin.call(t, "POST", path+"/apply", input.relayAccess, 409)
	admin.call(t, "POST", path+"/remove", input.relayAccess, 200)
	if list, err := m.load(); err != nil || len(list) != 0 || strings.Join(calls, ",") != "apply,check,remove" {
		t.Fatal("unexpected SSH operations")
	}
}

func TestRelayDestinationName(t *testing.T) {
	m := newRelayManager(t.TempDir())
	input := testRelayInput()
	const domain = "vpn.example.org"
	m.target = func(context.Context) (relayTarget, error) {
		return relayTarget{Host: "configured.example.org", Port: input.TargetPort}, nil
	}
	lookups, commands := 0, 0
	m.lookup = func(ctx context.Context, network, name string) ([]netip.Addr, error) {
		lookups++
		if _, ok := ctx.Deadline(); !ok || network != "ip4" || name != domain+"." {
			t.Fatal("expected a bounded absolute IPv4 lookup")
		}
		return []netip.Addr{netip.MustParseAddr("10.10.1.2"), netip.MustParseAddr("10.10.1.3")}, nil
	}
	m.execute = func(_ context.Context, action string, e relayEntry, _ relayCredentials, _ []int) (relayReply, string) {
		commands++
		if e.TargetIP != "10.10.1.2" || e.TargetHost != domain || !e.valid() {
			t.Fatalf("wrong destination: %s %s", e.TargetIP, e.TargetHost)
		}
		if action == "remove" {
			return relayReply{state: "removed"}, ""
		}
		return relayReply{state: "active"}, ""
	}
	input.TargetIP = " VPN.Example.ORG. "
	out, code := m.change(t.Context(), "create", "", input, input.relayAccess)
	if code != "" {
		t.Fatal(code)
	}
	item := out["relay"].(relayEntry)
	for _, action := range []string{"check", "apply", "remove"} {
		if _, code := m.change(t.Context(), action, item.ID, relayCreate{}, input.relayAccess); code != "" {
			t.Fatal(action, code)
		}
	}
	if lookups != 1 || commands != 4 {
		t.Fatalf("lookups %d, commands %d", lookups, commands)
	}
}

func TestRelayRejectsInvalidDestinationBeforeSSH(t *testing.T) {
	m := newRelayManager(t.TempDir())
	input := testRelayInput()
	m.target = func(context.Context) (relayTarget, error) { return relayTarget{Port: input.TargetPort}, nil }
	m.execute = func(context.Context, string, relayEntry, relayCredentials, []int) (relayReply, string) {
		t.Fatal("unexpected SSH call")
		return relayReply{}, ""
	}
	m.lookup = func(_ context.Context, _, name string) ([]netip.Addr, error) {
		switch name {
		case "missing.example.":
			return nil, errors.New("no DNS response")
		case "empty.example.":
			return nil, nil
		case "unsafe.example.":
			return []netip.Addr{netip.MustParseAddr("10.0.0.5"), netip.MustParseAddr("169.254.169.254")}, nil
		case "ipv6.example.":
			return []netip.Addr{netip.IPv6Loopback()}, nil
		default:
			t.Fatal("unexpected DNS lookup", name)
			return nil, nil
		}
	}
	for _, host := range []string{"https://vpn.example", "vpn.example:51820", "a.localhost", "127.0.0.1", "169.254.169.254", "vpn.example;id", ""} {
		input.TargetIP = host
		if _, code := m.change(t.Context(), "create", "", input, input.relayAccess); code != "relay_invalid" {
			t.Fatalf("%q: %s", host, code)
		}
	}
	for _, host := range []string{"missing.example", "empty.example", "unsafe.example", "ipv6.example"} {
		input.TargetIP = host
		if _, code := m.change(t.Context(), "create", "", input, input.relayAccess); code != "relay_target_dns" {
			t.Fatalf("%q: %s", host, code)
		}
	}
	if entries, err := m.load(); err != nil || len(entries) != 0 {
		t.Fatal("invalid destination left an entry")
	}
}

func TestRelayInterruptedInstallAndProfile(t *testing.T) {
	m := newRelayManager(t.TempDir())
	input := testRelayInput()
	m.target = func(context.Context) (relayTarget, error) { return relayTarget{Port: input.TargetPort}, nil }
	outcome := "relay_ssh_auth"
	m.execute = func(context.Context, string, relayEntry, relayCredentials, []int) (relayReply, string) {
		return relayReply{state: "active"}, outcome
	}
	ctx := context.Background()
	for _, code := range []string{"relay_ssh_auth", "relay_ssh_timeout"} {
		outcome = code
		if _, got := m.change(ctx, "create", "", input, input.relayAccess); got != code {
			t.Fatal(got)
		}
	}
	rows, err := m.load()
	if err != nil || len(rows) != 1 || rows[0].State != "pending" {
		t.Fatal("wrong pending entries")
	}
	payload, _ := json.Marshal(object{"relayId": rows[0].ID})
	if _, code := m.profileRequest(payload); code != "relay_not_found" {
		t.Fatal("pending route in profile")
	}
	outcome = ""
	if _, code := m.change(ctx, "apply", rows[0].ID, relayCreate{}, input.relayAccess); code != "" {
		t.Fatal(code)
	}
	original := fixture(t)
	original.Port, original.Cascade, original.CascadePort = input.TargetPort, "default.example.org", 51000
	p := peer{IP: "10.8.1.1"}
	p.rotate()
	_, serverPub := keyPair()
	for _, tc := range []struct{ body, endpoint string }{
		{"{}", "default.example.org:51000"},
		{`{"relayId":"direct"}`, original.Host + ":40123"},
		{string(payload), "relay.example.org:62000"},
	} {
		body, code := m.profileRequest([]byte(tc.body))
		if code != "" {
			t.Fatal(code)
		}
		cfg, code := profileConfig(original, bytes.NewReader(body))
		profile := profile(cfg, serverPub, p)
		if code != "" || !strings.Contains(profile["config"].(string), "Endpoint = "+tc.endpoint+"\n") || original.Cascade != "default.example.org" {
			t.Fatal(tc.endpoint)
		}
	}
	if _, code := m.profileRequest([]byte(`{"endpoint":"foreign.example.org","port":1}`)); code != "relay_invalid" {
		t.Fatal("accepted custom endpoint")
	}
	body, _ := m.profileRequest(payload)
	original.Port++
	if _, code := profileConfig(original, bytes.NewReader(body)); code != "relay_target_changed" {
		t.Fatal("ignored port change")
	}
}

func TestRelayAutomaticPort(t *testing.T) {
	input := testRelayInput()
	input.Port = nil
	m := newRelayManager(t.TempDir())
	m.target = func(context.Context) (relayTarget, error) { return relayTarget{Port: input.TargetPort}, nil }
	ctx := t.Context()
	var reserved []int
	var last relayEntry
	result := "active:30000"
	m.execute = func(_ context.Context, action string, e relayEntry, _ relayCredentials, ports []int) (relayReply, string) {
		last, reserved = e, ports
		return parseRelayReply(result, e.Port == 0)
	}
	for _, invalid := range []int{0, -1, 65536} {
		bad := input
		bad.Port = &invalid
		if _, code := m.change(ctx, "create", "", bad, bad.relayAccess); code != "relay_invalid" {
			t.Fatalf("manual port %d: %s", invalid, code)
		}
	}
	resp, code := m.change(ctx, "create", "", input, input.relayAccess)
	if code != "" || last.Port != 0 || resp["relay"].(relayEntry).Port != 30000 {
		t.Fatal("did not return assigned port", code)
	}
	first := last.ID
	result = "active"
	if _, code := m.change(ctx, "apply", first, relayCreate{}, input.relayAccess); code != "" || last.Port != 30000 {
		t.Fatal("reapply must use assigned port", code)
	}
	input.Name = "Second"
	result = "no_free_port"
	if _, code := m.change(ctx, "create", "", input, input.relayAccess); code != "relay_no_free_port" || len(reserved) != 1 || reserved[0] != 30000 {
		t.Fatal("expected reserved port and explicit exhaustion", code)
	}
	result = "active:50000"
	if _, code := m.change(ctx, "create", "", input, input.relayAccess); code != "relay_remote_error" {
		t.Fatal("accepted out-of-range remote port", code)
	}
	rows, err := m.load()
	if err != nil || len(rows) != 2 || rows[1].Port != 0 || rows[1].State != "pending" {
		t.Fatal("lost unknown outcome", err)
	}
	id := rows[1].ID
	result = "active:49999"
	recovered, code := m.change(ctx, "check", id, relayCreate{}, input.relayAccess)
	if code != "" || recovered["port"] != 49999 || last.ID != id || last.Port != 0 {
		t.Fatal("cannot recover assigned port by ID", code)
	}
	payload, _ := json.Marshal(object{"relayId": id})
	body, code := m.profileRequest(payload)
	if code != "" || !bytes.Contains(body, []byte(`"port":49999`)) {
		t.Fatal("profile is missing assigned port", code)
	}
	result = "removed"
	if _, code := m.change(ctx, "remove", id, relayCreate{}, input.relayAccess); code != "" || last.Port != 49999 {
		t.Fatal("removal must use assigned port", code)
	}
}

func TestRelayPortReplies(t *testing.T) {
	for _, reply := range []string{"active", "active:0", "active:29999", "active:50000", "active:030000", "active:30000\n", "removed:30000", "active:30000 extra"} {
		if _, code := parseRelayReply(reply, true); code != "relay_remote_error" {
			t.Errorf("unexpected auto response %q accepted", reply)
		}
	}
	if _, code := parseRelayReply("active:30000", false); code != "relay_remote_error" {
		t.Fatal("manual response cannot override port")
	}
	if reply, code := parseRelayReply("inactive:40000", true); code != "" || reply.state != "inactive" || reply.port != 40000 {
		t.Fatal("missing port for inactive relay")
	}
}

func TestRelayInputValidation(t *testing.T) {
	for _, host := range []string{"127.0.0.1", "169.254.169.254", "0.0.0.0", "224.1.2.3", "::1", "a.localhost", "host;id", "example.org\nPort=1", "-i", "test.example.org:22"} {
		if relayHost(host) {
			t.Errorf("accepted %q", host)
		}
	}
	if !relayHost("10.10.0.1") || !relayHost("relay.example.org") || relayErrorCode(errors.New("sensitive")) != "relay_remote_error" {
		t.Fatal("address or error filtering")
	}
}
