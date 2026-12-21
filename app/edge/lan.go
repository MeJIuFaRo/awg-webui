package main

import (
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"

	"github.com/MeJIuFaRo/awg-webui/loglevel"
)

// Local names must never be submitted to ACME or appear on the public leaf.
type lanSite struct {
	ips   []string
	pem   string
	renew time.Time
}

func (l *lanSite) certificate(now time.Time) error {
	if len(l.ips) == 0 {
		return nil
	}
	if err := os.MkdirAll(filepath.Dir(l.pem), 0700); err != nil {
		return err
	}
	cert, err := ensureFallback(l.pem, l.ips[0], now, l.ips[1:]...)
	if err != nil {
		return err
	}
	l.renew = cert.NotAfter.Add(-30 * 24 * time.Hour)
	loglevel.Infof("self-signed LAN active for %s, SHA256 %X", strings.Join(l.ips, ", "), sha256.Sum256(cert.Raw))
	return nil
}

// The Caddyfile's auto_https option is global. Apply per-listener settings
// after Caddy has generated the HTTP routes and ACME issuer configuration.
func (l lanSite) adapt(config string, internal []string) (string, error) {
	if len(l.ips) > 0 {
		config += fmt.Sprintf("\nhttps://%s {\n%s tls %s %s\n encode zstd gzip\n reverse_proxy 127.0.0.1:8080\n}\n", strings.Join(l.ips, ", https://"), accessLog, l.pem, l.pem)
	}
	cmd := exec.Command("caddy", "adapt", "--adapter", "caddyfile", "--config", "-")
	cmd.Stdin = strings.NewReader(config)
	raw, err := cmd.Output()
	if err != nil {
		return "", fmt.Errorf("adapt Caddy config: %w", err)
	}
	return serverPolicies(raw, l.ips, internal)
}

type object = map[string]any

func serverPolicies(raw []byte, ips, internal []string) (string, error) {
	var config object
	if err := json.Unmarshal(raw, &config); err != nil {
		return "", err
	}
	apps, _ := config["apps"].(object)
	httpApp, _ := apps["http"].(object)
	servers, _ := httpApp["servers"].(object)
	var plain, secure object
	for _, item := range servers {
		server, _ := item.(object)
		listen, _ := server["listen"].([]any)
		if len(listen) != 1 {
			continue
		}
		switch listen[0] {
		case ":80":
			plain = server
		case ":443":
			secure = server
		}
	}
	if plain == nil || secure == nil {
		return "", errors.New("expected separate Caddy listeners on :80 and :443")
	}
	// Caddy still answers HTTP-01 challenges before the catch-all 404.
	// Certificate management belongs to the HTTPS listener alone.
	httpAuto, _ := plain["automatic_https"].(object)
	if httpAuto == nil {
		httpAuto = object{}
		plain["automatic_https"] = httpAuto
	}
	httpAuto["disable"] = true

	if len(ips) > 0 {
		auto, _ := secure["automatic_https"].(object)
		policies, _ := secure["tls_connection_policies"].([]any)
		if auto == nil || len(policies) == 0 {
			return "", errors.New("missing Caddy LAN TLS policy")
		}
		auto["skip_certificates"] = ips
		// IP literals normally have no SNI. Preserve the public default for
		// external peers, the edge loopback probe and the web container probe.
		lan := object{
			"match": object{"sni": []string{""}, "remote_ip": object{
				"ranges":     []string{"10.0.0.0/8", "172.16.0.0/12", "192.168.0.0/16"},
				"not_ranges": internal,
			}},
			"default_sni": ips[0],
		}
		secure["tls_connection_policies"] = append([]any{lan}, policies...)
	}
	data, err := json.Marshal(config)
	return string(data), err
}

func (s *site) prepareConfigs(ips []string, now time.Time) error {
	var internal []string
	if len(ips) > 0 {
		s.lan = lanSite{ips: ips, pem: filepath.Join(filepath.Dir(s.pem), "lan.pem")}
		if err := s.lan.certificate(now); err != nil {
			return err
		}
		addrs, err := net.InterfaceAddrs()
		if err != nil {
			return err
		}
		for _, addr := range addrs {
			if subnet, ok := addr.(*net.IPNet); ok && subnet.IP.To4() != nil && subnet.IP.IsPrivate() {
				internal = append(internal, subnet.String())
			}
		}
	}
	var err error
	if s.normal, err = s.lan.adapt(s.normal, internal); err != nil {
		return err
	}
	s.backupConfig, err = s.lan.adapt(s.backupConfig, internal)
	return err
}
