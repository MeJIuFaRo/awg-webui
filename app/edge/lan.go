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

// The Caddyfile adapter handles the original issuer, email, certificate tags
// and HTTP routes. Only native TLS policies can match a no-SNI connection
// by its direct peer. Do not rely on X-Forwarded-For for this decision.
func (l lanSite) adapt(config string, internal []string) (string, error) {
	config += fmt.Sprintf("\nhttps://%s {\n%s tls %s %s\n encode zstd gzip\n reverse_proxy web:8080\n}\n", strings.Join(l.ips, ", https://"), accessLog, l.pem, l.pem)
	cmd := exec.Command("caddy", "adapt", "--adapter", "caddyfile", "--config", "-")
	cmd.Stdin = strings.NewReader(config)
	raw, err := cmd.Output()
	if err != nil {
		return "", fmt.Errorf("adapt Caddy LAN config: %w", err)
	}
	return lanPolicy(raw, l.ips, internal)
}

type object = map[string]any

func lanPolicy(raw []byte, ips, internal []string) (string, error) {
	var config object
	if err := json.Unmarshal(raw, &config); err != nil {
		return "", err
	}
	apps, _ := config["apps"].(object)
	httpApp, _ := apps["http"].(object)
	servers, _ := httpApp["servers"].(object)
	for _, item := range servers {
		server, _ := item.(object)
		listen, _ := server["listen"].([]any)
		if len(listen) != 1 || listen[0] != ":443" {
			continue
		}
		auto, _ := server["automatic_https"].(object)
		policies, _ := server["tls_connection_policies"].([]any)
		if auto == nil || len(policies) == 0 || len(ips) == 0 {
			break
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
		server["tls_connection_policies"] = append([]any{lan}, policies...)
		data, err := json.Marshal(config)
		return string(data), err
	}
	return "", errors.New("missing Caddy HTTPS server or LAN TLS policy")
}

func (s *site) configureLAN(ips []string, now time.Time) error {
	if len(ips) == 0 {
		return nil
	}
	s.lan = lanSite{ips: ips, pem: filepath.Join(filepath.Dir(s.pem), "lan.pem")}
	if err := s.lan.certificate(now); err != nil {
		return err
	}
	addrs, err := net.InterfaceAddrs()
	if err != nil {
		return err
	}
	var internal []string
	for _, addr := range addrs {
		if subnet, ok := addr.(*net.IPNet); ok && subnet.IP.To4() != nil && subnet.IP.IsPrivate() {
			internal = append(internal, subnet.String())
		}
	}
	if s.normal, err = s.lan.adapt(s.normal, internal); err != nil {
		return err
	}
	s.backupConfig, err = s.lan.adapt(s.backupConfig, internal)
	return err
}
