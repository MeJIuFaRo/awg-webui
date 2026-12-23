package main

import (
	"context"
	_ "embed"
	"encoding/base64"
	"fmt"
	"net"
	"net/netip"
	"regexp"
	"strconv"
	"strings"
	"time"
)

// Only this program, never a command or script from a browser, is sent over SSH.
//
//go:embed relay_remote.sh
var relayProgram []byte

var (
	relayID    = regexp.MustCompile(`^[0-9a-f]{32}$`)
	relayLogin = regexp.MustCompile(`^[a-zA-Z_][a-zA-Z0-9_.-]{0,31}$`)
)

func relayIPv4(value string) bool {
	ip, err := netip.ParseAddr(value)
	return err == nil && ip.Is4() && (ip.IsPrivate() || publicIPv4(value))
}

func relayHost(value string) bool {
	return relayIPv4(value) || (validHost(value) && value != "localhost" && !strings.HasSuffix(value, ".localhost"))
}

func validRelayPort(port int) bool { return port > 0 && port <= 65535 }

func validRelayFingerprint(value string) bool {
	raw, ok := strings.CutPrefix(value, "SHA256:")
	sum, err := base64.RawStdEncoding.Strict().DecodeString(raw)
	return ok && err == nil && len(sum) == 32 && len(raw) == 43
}

type relayLookup func(context.Context, string, string) ([]netip.Addr, error)

// Only pass checked IPv4 addresses to SSH or the forwarding script. Reject an
// entire answer if it includes a disallowed address, regardless of record order.
func lookupRelayIPv4(ctx context.Context, host string, lookup relayLookup) (string, bool) {
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	ips, err := lookup(ctx, "ip4", host+".")
	if err != nil || len(ips) == 0 {
		return "", false
	}
	for _, ip := range ips {
		if !relayIPv4(ip.Unmap().String()) {
			return "", false
		}
	}
	return ips[0].Unmap().String(), true
}

func relayAddress(ctx context.Context, host string, port int) (string, string) {
	if !relayHost(host) || !validRelayPort(port) {
		return "", "relay_invalid"
	}
	if !relayIPv4(host) {
		ip, ok := lookupRelayIPv4(ctx, host, net.DefaultResolver.LookupNetIP)
		if !ok {
			return "", "relay_ssh_unreachable"
		}
		host = ip
	}
	return net.JoinHostPort(host, strconv.Itoa(port)), ""
}

// Keep network errors, key material, stderr and remote-controlled text out of
// API responses and the journal.
func relayErrorCode(err error) string {
	switch err.Error() {
	case "relay_ssh_unreachable", "relay_ssh_timeout", "relay_host_key_changed", "relay_ssh_auth",
		"relay_invalid_key", "relay_invalid_credentials", "relay_sudo", "relay_remote_error":
		return err.Error()
	}
	return "relay_remote_error"
}

func probeRelay(ctx context.Context, host string, port int) (string, string) {
	addr, code := relayAddress(ctx, host, port)
	if code != "" {
		return "", code
	}
	fp, err := relayFingerprint(ctx, addr)
	if err != nil {
		return "", relayErrorCode(err)
	}
	if !validRelayFingerprint(fp) {
		return "", "relay_remote_error"
	}
	return fp, ""
}

type relayReply struct {
	state string
	port  int
}

func manageRelay(ctx context.Context, action string, item relayEntry, creds relayCredentials, reserved []int) (relayReply, string) {
	if !item.valid() || (action != "apply" && action != "check" && action != "remove") {
		return relayReply{}, "relay_invalid"
	}
	addr, code := relayAddress(ctx, item.SSHHost, item.SSHPort)
	if code != "" {
		return relayReply{}, code
	}
	if action == "apply" && addr == net.JoinHostPort(item.TargetIP, strconv.Itoa(item.SSHPort)) {
		return relayReply{}, "relay_loop"
	}
	port := strconv.Itoa(item.Port)
	if item.Port == 0 {
		port = "auto"
	}
	args := fmt.Sprintf("%s %s %s %s %d", action, item.ID, port, item.TargetIP, item.TargetPort)
	if len(reserved) > 0 {
		ports := make([]string, len(reserved))
		for i, n := range reserved {
			ports[i] = strconv.Itoa(n)
		}
		args += " " + strings.Join(ports, ",")
	}
	result, err := runRelaySSH(ctx, addr, item.Username, item.Fingerprint, creds, args, relayProgram)
	if err != nil {
		return relayReply{}, relayErrorCode(err)
	}
	return parseRelayReply(result, item.Port == 0)
}

// An auto request must recover the actual port before the relay can appear in
// a client profile. Manual and previously resolved ports cannot be replaced.
func parseRelayReply(result string, auto bool) (relayReply, string) {
	if state, raw, ok := strings.Cut(result, ":"); ok {
		port, err := strconv.Atoi(raw)
		if !auto || (state != "active" && state != "inactive") || err != nil || len(raw) != 5 || port < 30000 || port > 49999 {
			return relayReply{}, "relay_remote_error"
		}
		return relayReply{state: state, port: port}, ""
	}
	switch result {
	case "active", "inactive":
		if auto {
			return relayReply{}, "relay_remote_error"
		}
		return relayReply{state: result}, ""
	case "missing", "removed":
		return relayReply{state: result}, ""
	case "invalid", "not_root", "unsupported", "nft_missing", "busy", "conflict", "port_busy", "no_free_port",
		"loop", "firewall", "no_route", "apply_failed", "remove_failed", "rollback_failed":
		return relayReply{}, "relay_" + result
	}
	return relayReply{}, "relay_remote_error"
}
