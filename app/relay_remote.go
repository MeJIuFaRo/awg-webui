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

// Resolve once per connection and pass the checked numeric address to SSH.
// Explicit private IPv4 addresses are supported for relays inside a LAN.
func relayAddress(ctx context.Context, host string, port int) (string, string) {
	if !relayHost(host) || !validRelayPort(port) {
		return "", "relay_invalid"
	}
	if !relayIPv4(host) {
		deadline, cancel := context.WithTimeout(ctx, 5*time.Second)
		defer cancel()
		ips, err := net.DefaultResolver.LookupNetIP(deadline, "ip4", host+".")
		if err != nil || len(ips) == 0 {
			return "", "relay_ssh_unreachable"
		}
		for _, ip := range ips {
			if !relayIPv4(ip.Unmap().String()) {
				return "", "relay_invalid"
			}
		}
		host = ips[0].Unmap().String()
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

func manageRelay(ctx context.Context, action string, item relayEntry, creds relayCredentials) (string, string) {
	if !item.valid() || (action != "apply" && action != "check" && action != "remove") {
		return "", "relay_invalid"
	}
	addr, code := relayAddress(ctx, item.SSHHost, item.SSHPort)
	if code != "" {
		return "", code
	}
	if action == "apply" && addr == net.JoinHostPort(item.TargetIP, strconv.Itoa(item.SSHPort)) {
		return "", "relay_loop"
	}
	args := fmt.Sprintf("%s %s %d %s %d", action, item.ID, item.Port, item.TargetIP, item.TargetPort)
	result, err := runRelaySSH(ctx, addr, item.Username, item.Fingerprint, creds, args, relayProgram)
	if err != nil {
		return "", relayErrorCode(err)
	}
	switch result {
	case "active", "inactive", "missing", "removed":
		return result, ""
	case "invalid", "not_root", "unsupported", "nft_missing", "busy", "conflict", "port_busy",
		"loop", "firewall", "no_route", "apply_failed", "remove_failed", "rollback_failed":
		return "", "relay_" + result
	}
	return "", "relay_remote_error"
}
