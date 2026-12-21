package main

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"errors"
	"log"
	"net"
	"net/http"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"strings"
	"syscall"
	"time"

	"github.com/MeJIuFaRo/awg-webui/loglevel"
)

type process struct {
	cmd  *exec.Cmd
	done <-chan error
}

func (p *process) stop() {
	if p == nil || p.done == nil {
		return
	}
	_ = p.cmd.Process.Signal(syscall.SIGTERM)
	select {
	case <-p.done:
	case <-time.After(5 * time.Second):
		_ = p.cmd.Process.Kill()
		<-p.done
	}
}

func startPanel() (*process, error) {
	cmd := exec.Command("/app", "web-local")
	cmd.Stdout, cmd.Stderr = os.Stdout, os.Stderr
	cmd.SysProcAttr = &syscall.SysProcAttr{
		Credential: &syscall.Credential{Uid: 10001, Gid: 10001, Groups: []uint32{10002}},
	}
	if err := cmd.Start(); err != nil {
		return nil, err
	}
	// The panel is the only child that needs the bootstrap credentials.
	os.Unsetenv("WEB_PASSWORD")
	os.Unsetenv("WEB_USERNAME")
	done := make(chan error, 1)
	go func() { done <- cmd.Wait() }()
	return &process{cmd, done}, nil
}

func checkPanel() error {
	client := http.Client{Timeout: 2 * time.Second}
	r, err := client.Get("http://127.0.0.1:8080/health")
	if err != nil {
		return err
	}
	r.Body.Close()
	if r.StatusCode != 200 {
		return errors.New("panel unavailable")
	}
	return nil
}

type proxyServer struct {
	site
	logs    caddyLogs
	process *process
	config  string
	manual  *x509.Certificate
	monitor monitor
}

func (p *proxyServer) start(config string) error {
	cmd := exec.Command("/app", "caddy-run")
	cmd.SysProcAttr = &syscall.SysProcAttr{Credential: &syscall.Credential{Uid: 0, Gid: 0}}
	cmd.Stdin = strings.NewReader(config)
	done, err := p.logs.start(cmd)
	if err != nil {
		return err
	}
	p.process, p.config = &process{cmd, done}, config
	return nil
}

func (p *proxyServer) automatic(now time.Time) (string, error) {
	if p.managedReady(now) {
		return p.normal, nil
	}
	if err := os.MkdirAll(filepath.Dir(p.pem), 0700); err != nil {
		return "", err
	}
	if _, err := ensureFallback(p.pem, p.host, now); err != nil {
		return "", err
	}
	return p.backupConfig, nil
}

func validateConfig(config string) error {
	ctx, cancel := context.WithTimeout(context.Background(), 6*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, "caddy", "validate", "--config", "-")
	cmd.Stdin = strings.NewReader(config)
	return cmd.Run()
}

// For a manual certificate the administrator supplied the exact leaf to
// expect. Complete a local TLS handshake pinned to that leaf, without asking
// the system trust store or checking the DNS/IP names in the certificate.
func (s site) presentsManual(want *x509.Certificate) bool {
	cfg := &tls.Config{
		MinVersion:         tls.VersionTLS12,
		ServerName:         s.host,
		InsecureSkipVerify: true, // verification is replaced by the exact pin below
		VerifyConnection: func(state tls.ConnectionState) error {
			now := time.Now()
			if len(state.PeerCertificates) == 0 || !want.Equal(state.PeerCertificates[0]) ||
				now.Before(want.NotBefore) || !now.Before(want.NotAfter) {
				return errors.New("unexpected manual certificate")
			}
			return nil
		},
	}
	conn, err := tls.DialWithDialer(&net.Dialer{Timeout: 2 * time.Second}, "tcp", "127.0.0.1:443", cfg)
	if err != nil {
		return false
	}
	conn.Close()
	return true
}

func (p *proxyServer) waitForTLS(want *x509.Certificate) error {
	deadline := time.Now().Add(8 * time.Second)
	for time.Now().Before(deadline) {
		if want != nil {
			if p.presentsManual(want) {
				return nil
			}
		} else {
			now := time.Now()
			live, managed := p.probe(now)
			if managed || p.isFallback(live, now) {
				return nil
			}
		}
		select {
		case <-p.process.done:
			p.process = nil
			return errors.New("Caddy exited while loading certificate")
		case <-time.After(150 * time.Millisecond):
		}
	}
	return errors.New("TLS certificate activation timed out")
}

// Keep the last working pair intact until Caddy presents the candidate on
// loopback. A container restart during a change therefore recovers safely.
func (p *proxyServer) change(next *manualPair) error {
	var cfg, permanent string
	var err error
	var want *x509.Certificate
	if next == nil {
		cfg, err = p.automatic(time.Now())
		permanent = cfg
	} else {
		defer clear(next.data)
		want = next.leaf
		temp := filepath.Join(controlDir, "candidate.pem")
		if err = writePair(temp, next.data); err != nil {
			return err
		}
		defer os.Remove(temp)
		if permanent, err = p.manualConfig(p.manualPath()); err == nil {
			cfg, err = p.manualConfig(temp)
		}
	}
	if err != nil {
		return err
	}
	if err = validateConfig(cfg); err != nil {
		return err
	}
	previous := p.config
	p.process.stop()
	p.process = nil
	if err = p.start(cfg); err == nil {
		err = p.waitForTLS(want)
	}
	if err == nil {
		if next == nil {
			err = os.Remove(p.manualPath())
			if errors.Is(err, os.ErrNotExist) {
				err = nil
			}
		} else {
			err = writePair(p.manualPath(), next.data)
		}
	}
	if err != nil {
		p.process.stop()
		p.process = nil
		if rollback := p.start(previous); rollback != nil {
			return rollback
		}
		return err
	}
	p.config, p.manual = permanent, want
	p.monitor = monitor{site: p.site}
	if permanent == p.backupConfig {
		p.monitor.refresh = time.Now().Add(7 * 24 * time.Hour)
	}
	return nil
}

func (s site) isFallback(leaf *x509.Certificate, now time.Time) bool {
	info, err := os.Lstat(s.pem)
	if leaf == nil || err != nil || info.Mode() != 0600 {
		return false
	}
	data, err := os.ReadFile(s.pem)
	if err != nil {
		return false
	}
	expected := reusableFallback(data, s.host, now)
	return expected != nil && leaf.Equal(expected)
}

// Normal renewals happen inside Caddy. Only a change of TLS mode or a LAN
// certificate replacement requires a new proxy process.
func supervise(s site) error {
	ctx, cancel := signal.NotifyContext(context.Background(), syscall.SIGTERM, syscall.SIGINT)
	defer cancel()
	panel, err := startPanel()
	if err != nil {
		return err
	}
	defer panel.stop()
	now := time.Now()
	p := proxyServer{site: s, logs: caddyLogs{output: os.Stderr, enabled: loglevel.Enabled},
		monitor: monitor{site: s, nextCheck: now.Add(initialWait)}}
	loglevel.Diagnostics(func() {
		if report := p.logs.summary(s.probe); report != "" {
			loglevel.Debugf("%s", report)
		}
	})
	config := s.normal
	if pair := s.storedPair(now); pair != nil {
		clear(pair.data)
		candidate, err := s.manualConfig(s.manualPath())
		if err == nil && validateConfig(candidate) == nil {
			p.manual, config = pair.leaf, candidate
		} else {
			log.Print("WARNING Could not load manual certificate, using automatic HTTPS")
		}
	}
	if err := p.start(config); err != nil {
		return err
	}
	defer func() { p.process.stop() }()
	ctl := &tlsControl{host: s.host, current: p.manual, changes: make(chan *manualPair, 1)}
	listener, err := ctl.listen()
	if err != nil {
		return err
	}
	defer listener.Close()
	ticker := time.NewTicker(pollInterval)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return nil
		case err := <-panel.done:
			panel.done = nil
			return errors.Join(errors.New("web process stopped"), err)
		case err := <-p.process.done:
			p.process = nil
			return errors.Join(errors.New("Caddy stopped"), err)
		case next := <-ctl.changes:
			err := p.change(next)
			ctl.finish(p.manual, err != nil)
			if err != nil {
				log.Print("ERROR Could not apply TLS certificate")
				if p.process == nil {
					return err
				}
			}
		case now := <-ticker.C:
			var next string
			if p.manual != nil {
				if !now.Before(p.manual.NotAfter) || now.Before(p.manual.NotBefore) {
					if err := p.change(nil); err != nil {
						return err
					}
					ctl.expired()
					log.Print("WARNING Manual certificate no longer valid, using automatic HTTPS")
				}
			} else {
				next, err = p.monitor.check(now, s.probe)
				if err != nil {
					log.Printf("WARNING TLS fallback: %v", err)
				}
			}
			if !p.lan.renew.IsZero() && !now.Before(p.lan.renew) {
				if err := p.lan.certificate(now); err != nil {
					log.Printf("WARNING LAN certificate: %v", err)
					p.lan.renew = now.Add(time.Hour)
				} else if next == "" {
					next = p.config
				}
			}
			if next != "" {
				p.process.stop()
				p.process = nil
				if err := p.start(next); err != nil {
					return err
				}
			}
		}
	}
}
