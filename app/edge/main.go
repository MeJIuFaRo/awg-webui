// The edge image supervises the stock Caddy process. Caddy is still the
// only TLS listener and the only ACME client; the admin API stays disabled.
package main

import (
	"bytes"
	"crypto/sha256"
	"crypto/tls"
	"crypto/x509"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"net"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"regexp"
	"strings"
	"syscall"
	"time"

	"github.com/MeJIuFaRo/awg-webui/loglevel"
	"github.com/MeJIuFaRo/awg-webui/paneladdr"
)

const (
	primaryCA    = "acme-v02.api.letsencrypt.org"
	stagingCA    = "acme-staging-v02.api.letsencrypt.org"
	initialWait  = 20 * time.Second
	pollInterval = 5 * time.Second
)

type site struct {
	lan                                      lanSite
	host, managed, pem, normal, backupConfig string
	staging                                  bool
}

// Accept only the single-site template produced by the agent. In particular,
// never select a staging certificate when using the production directory.
func newSite(data, host, config string) (site, error) {
	var s site
	if !regexp.MustCompile(`^[a-z0-9][a-z0-9.-]{0,251}[a-z0-9]$`).MatchString(host) ||
		!strings.Contains(config, "\nhttps://"+host+" {\n") ||
		strings.Count(config, "\n tls {\n") != 1 || strings.Count(config, "\n auto_https disable_redirects\n") != 1 {
		return s, errors.New("unexpected AWG WebUI Caddyfile or host")
	}
	s.host = host
	issuer := primaryCA
	if strings.Contains(config, "\n   dir https://"+stagingCA+"/directory\n") {
		s.staging = true
		issuer = stagingCA
	} else if !strings.Contains(config, "\n   dir https://"+primaryCA+"/directory\n") {
		return s, errors.New("unexpected ACME directory")
	}
	s.managed = filepath.Join(data, "caddy", "certificates", issuer+"-directory", host, host)
	s.pem = filepath.Join(data, "awg-webui", "fallback.pem")
	config = strings.Replace(config, "\n tls {", "\n"+accessLog+" tls {", 1)
	// Keep automation enabled even while a manually loaded certificate is selected.
	s.normal = strings.Replace(config, "auto_https disable_redirects", "auto_https disable_redirects ignore_loaded_certs", 1) + "\n:443 {\n respond 404\n}\n"
	s.backupConfig = strings.Replace(s.normal, "\n tls {", "\n tls "+s.pem+" "+s.pem+" {", 1)
	return s, nil
}

func (s site) usable(certs []*x509.Certificate, now time.Time) bool {
	if len(certs) == 0 {
		return false
	}
	leaf := certs[0]
	if now.Before(leaf.NotBefore) || !now.Before(leaf.NotAfter) || leaf.VerifyHostname(s.host) != nil ||
		bytes.Equal(leaf.RawIssuer, leaf.RawSubject) {
		return false
	}
	// Explicit ACME staging is not publicly trusted.
	if s.staging {
		return true
	}
	opts := x509.VerifyOptions{DNSName: s.host, CurrentTime: now, Intermediates: x509.NewCertPool()}
	for _, cert := range certs[1:] {
		opts.Intermediates.AddCert(cert)
	}
	_, err := leaf.Verify(opts)
	return err == nil
}

func (s site) managedReady(now time.Time) bool {
	// CertMagic publishes three resources. Ignore an incomplete replacement.
	meta, err := os.ReadFile(s.managed + ".json")
	var record map[string]json.RawMessage
	if err != nil || json.Unmarshal(meta, &record) != nil || record == nil {
		return false
	}
	pair, err := tls.LoadX509KeyPair(s.managed+".crt", s.managed+".key")
	if err != nil {
		return false
	}
	var chain []*x509.Certificate
	for _, der := range pair.Certificate {
		cert, err := x509.ParseCertificate(der)
		if err != nil {
			return false
		}
		chain = append(chain, cert)
	}
	return s.usable(chain, now)
}

// probe performs a real handshake without sending HTTP credentials. A
// verification error still lets us identify our exact, untrusted fallback.
func (s site) probe(now time.Time) (*x509.Certificate, bool) {
	conn, err := tls.DialWithDialer(&net.Dialer{Timeout: 2 * time.Second}, "tcp", "127.0.0.1:443", &tls.Config{ServerName: s.host, MinVersion: tls.VersionTLS12})
	if err == nil {
		defer conn.Close()
		chain := conn.ConnectionState().PeerCertificates
		return chain[0], s.usable(chain, now)
	}
	var invalid *tls.CertificateVerificationError
	if errors.As(err, &invalid) && len(invalid.UnverifiedCertificates) > 0 {
		chain := invalid.UnverifiedCertificates
		return chain[0], s.staging && s.usable(chain, now)
	}
	return nil, false
}

type monitor struct {
	site
	nextCheck, refresh, retryACME time.Time
	fallback                      *x509.Certificate // confirmed by a handshake
	recheck                       bool
}

func (m *monitor) check(now time.Time, probe func(time.Time) (*x509.Certificate, bool)) (string, error) {
	if now.Before(m.nextCheck) {
		return "", nil
	}
	if m.fallback != nil && now.Before(m.refresh) && (now.Before(m.retryACME) || !m.managedReady(now)) {
		return "", nil
	}
	live, managed := probe(now)
	// A local timeout alone must not replace a valid certificate. Give
	// Caddy one more tick, but never wait on an expired or missing pair.
	if live == nil && !m.recheck && m.managedReady(now) {
		m.recheck = true
		m.nextCheck = now.Add(pollInterval)
		return "", nil
	}
	m.recheck = false
	if managed {
		if m.fallback != nil || !m.retryACME.IsZero() {
			loglevel.Infof("ACME certificate active for %s", m.host)
		}
		m.fallback = nil
		m.retryACME = time.Time{}
		// No need to keep reading private keys while a valid certificate is in use.
		m.nextCheck = now.Add(5 * time.Minute)
		if live.NotAfter.Before(m.nextCheck) {
			m.nextCheck = live.NotAfter
		}
		return "", nil
	}
	if err := os.MkdirAll(filepath.Dir(m.pem), 0700); err != nil {
		return "", err
	}
	cert, err := ensureFallback(m.pem, m.host, now)
	if err != nil {
		return "", err
	}
	if live != nil && live.Equal(cert) {
		if m.fallback == nil {
			loglevel.Infof("self-signed fallback active for %s, SHA256 %X", m.host, sha256.Sum256(cert.Raw))
		}
		m.fallback = cert
		if !now.Before(m.retryACME) && m.managedReady(now) {
			// Verify the new process on the next tick. Back off if it still
			// cannot present the expected certificate.
			m.retryACME = now.Add(time.Minute)
			m.fallback = nil
			return m.normal, nil
		}
		if now.Before(m.refresh) {
			return "", nil
		}
	}
	// A weekly restart also re-arms Caddy's finite ACME retry cycle.
	m.fallback = nil
	m.refresh = now.Add(7 * 24 * time.Hour)
	renew := cert.NotAfter.Add(-30 * 24 * time.Hour)
	if renew.Before(m.refresh) {
		m.refresh = renew
	}
	return m.backupConfig, nil
}

// Caddy shares its certificate cache across config reloads. A fresh process
// on a mode change discards expired leaves and restarts any cancelled ACME
// renewal. Ordinary renewals are handled in place by Caddy as usual.
func supervise(s site) error {
	events := make(chan os.Signal, 2)
	signal.Notify(events, syscall.SIGTERM, syscall.SIGINT)
	defer signal.Stop(events)
	m := monitor{site: s, nextCheck: time.Now().Add(initialWait)}
	ticker := time.NewTicker(pollInterval)
	defer ticker.Stop()
	logs := caddyLogs{output: os.Stderr, enabled: loglevel.Enabled}
	// Keep diagnostic handshakes independent of the monitor and its ACME timers.
	probe := s.probe
	loglevel.Diagnostics(func() {
		if report := logs.summary(probe); report != "" {
			loglevel.Debugf("%s", report)
		}
	})
	config := s.normal
	for {
		args := []string{"run", "--config", "-"}
		if len(s.lan.ips) == 0 {
			args = append(args, "--adapter", "caddyfile")
		}
		cmd := exec.Command("caddy", args...)
		active := config
		cmd.Stdin = strings.NewReader(config)
		done, err := logs.start(cmd)
		if err != nil {
			return err
		}
		config = ""
		for config == "" {
			select {
			case err := <-done:
				return err
			case sig := <-events:
				if err := cmd.Process.Signal(sig); err != nil {
					return err
				}
				return <-done
			case now := <-ticker.C:
				next, err := m.check(now, s.probe)
				if err != nil {
					log.Printf("WARNING TLS fallback: %v", err)
					continue
				}
				config = next
				if !s.lan.renew.IsZero() && !now.Before(s.lan.renew) {
					if err := s.lan.certificate(now); err != nil {
						log.Printf("WARNING LAN certificate: %v", err)
						s.lan.renew = now.Add(time.Hour)
					} else if config == "" {
						config = active
					}
				}
			}
		}
		if err := cmd.Process.Signal(syscall.SIGTERM); err != nil {
			return err
		}
		// An open request must not block certificate recovery indefinitely.
		select {
		case <-done:
		case <-events:
			return <-done
		case <-time.After(5 * time.Second):
			if err := cmd.Process.Kill(); err != nil && !errors.Is(err, os.ErrProcessDone) {
				return err
			}
			<-done
		}
	}
}

func run() error {
	host, err := os.ReadFile("/proxy/host")
	if err != nil {
		return err
	}
	cfg, err := os.ReadFile("/proxy/Caddyfile")
	if err != nil {
		return err
	}
	s, err := newSite("/data", strings.TrimSpace(string(host)), string(cfg))
	if err != nil {
		return fmt.Errorf("edge configuration: %w", err)
	}
	if len(os.Args) == 2 && os.Args[1] == "check" {
		now := time.Now()
		cert, trusted := s.probe(now)
		if trusted {
			return nil
		}
		if info, err := os.Lstat(s.pem); cert != nil && err == nil && info.Mode() == 0600 {
			data, err := os.ReadFile(s.pem)
			if err == nil {
				expected := reusableFallback(data, s.host, now)
				if expected != nil && cert.Equal(expected) {
					return nil
				}
			}
		}
		return errors.New("no usable managed or fallback TLS certificate")
	}
	loglevel.Start()
	ips, err := paneladdr.Read()
	if err != nil {
		return err
	}
	if err := s.configureLAN(ips, time.Now()); err != nil {
		return fmt.Errorf("LAN configuration: %w", err)
	}
	return supervise(s)
}

func main() {
	if err := run(); err != nil {
		log.Fatal("ERROR ", err)
	}
}
