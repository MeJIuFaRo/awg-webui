package main

import (
	"bytes"
	"crypto/sha256"
	"crypto/x509"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"sync"
	"time"
)

const controlDir = "/run/awg-tls"

type manualPair struct {
	leaf *x509.Certificate
	data []byte
}

func (s site) manualPath() string {
	return filepath.Join(filepath.Dir(s.pem), "manual.pem")
}

func (s site) storedPair(now time.Time) *manualPair {
	path := s.manualPath()
	info, err := os.Lstat(path)
	if err != nil || info.Mode() != 0600 || info.Size() > manualCertPEMLimit+manualKeyPEMLimit+2 {
		return nil
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		return nil
	}
	split := bytes.LastIndex(raw, []byte("-----BEGIN "))
	if split <= 0 {
		return nil
	}
	leaf, code := validateManual(bytes.TrimSpace(raw[:split]), bytes.TrimSpace(raw[split:]), now)
	if code != "" {
		return nil
	}
	return &manualPair{leaf, raw}
}

func writePair(path string, data []byte) error {
	if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
		return err
	}
	f, err := os.CreateTemp(filepath.Dir(path), ".pair-*")
	if err != nil {
		return err
	}
	defer os.Remove(f.Name())
	if _, err = f.Write(data); err == nil {
		err = f.Sync()
	}
	if err = errors.Join(err, f.Close()); err != nil {
		return err
	}
	return os.Rename(f.Name(), path)
}

// Start from the fallback configuration to preserve its explicit certificate
// selection, LAN routing, access log filters, and HTTP-01 listener.
func (s site) manualConfig(path string) (string, error) {
	var doc object
	if err := json.Unmarshal([]byte(s.backupConfig), &doc); err != nil {
		return "", err
	}
	apps, _ := doc["apps"].(object)
	tlsApp, _ := apps["tls"].(object)
	certs, _ := tlsApp["certificates"].(object)
	files, _ := certs["load_files"].([]any)
	replaced := false
	for _, v := range files {
		item, _ := v.(object)
		if item["certificate"] == s.pem && item["key"] == s.pem {
			item["certificate"], item["key"] = path, path
			replaced = true
		}
	}
	httpApp, _ := apps["http"].(object)
	servers, _ := httpApp["servers"].(object)
	for _, v := range servers {
		srv, _ := v.(object)
		listen, _ := srv["listen"].([]any)
		if len(listen) == 1 && listen[0] == ":443" && replaced {
			if auto, _ := srv["automatic_https"].(object); auto != nil {
				auto["disable_certificates"] = true
				delete(auto, "ignore_loaded_certificates")
				b, err := json.Marshal(doc)
				return string(b), err
			}
		}
	}
	return "", errors.New("missing external TLS certificate policy")
}

type tlsControl struct {
	mu      sync.Mutex
	host    string
	current *x509.Certificate
	pending bool
	failed  bool
	changes chan *manualPair // nil selects automatic HTTPS
}

func (c *tlsControl) finish(cert *x509.Certificate, failed bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.current, c.pending, c.failed = cert, false, failed
}

// Do not consume a pending administrator request if expiry coincides with it.
func (c *tlsControl) expired() {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.current = nil
}

func describeCertificate(host string, cert *x509.Certificate, pending bool) object {
	status := object{"mode": "auto", "host": host, "pending": pending}
	if cert != nil {
		status["mode"] = "manual"
		status["expires"] = cert.NotAfter.Unix()
		status["fingerprint"] = fmt.Sprintf("%X", sha256.Sum256(cert.Raw))
	}
	return status
}

func (c *tlsControl) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Cache-Control", "no-store")
	reject := func(status int, reason string) {
		w.WriteHeader(status)
		_ = json.NewEncoder(w).Encode(object{"error": reason})
	}
	if r.URL.Path != "/certificate" {
		reject(404, "unavailable")
		return
	}
	if r.Method == http.MethodGet {
		c.mu.Lock()
		status := describeCertificate(c.host, c.current, c.pending)
		if c.failed {
			status["error"] = "apply_failed"
		}
		c.mu.Unlock()
		_ = json.NewEncoder(w).Encode(status)
		return
	}
	var next *manualPair
	var cert *x509.Certificate
	switch r.Method {
	case http.MethodPut:
		var v struct{ Certificate, PrivateKey string }
		d := json.NewDecoder(http.MaxBytesReader(w, r.Body, 256<<10))
		d.DisallowUnknownFields()
		if d.Decode(&v) != nil || d.Decode(&struct{}{}) != io.EOF {
			reject(400, "invalid_certificate")
			return
		}
		if len(v.Certificate) > manualCertPEMLimit || len(v.PrivateKey) > manualKeyPEMLimit {
			reject(413, "too_large")
			return
		}
		chain, key := bytes.TrimSpace([]byte(v.Certificate)), bytes.TrimSpace([]byte(v.PrivateKey))
		var code string
		cert, code = validateManual(chain, key, time.Now())
		if code != "" {
			reject(400, code)
			return
		}
		next = &manualPair{cert, bytes.Join([][]byte{chain, key, nil}, []byte("\n"))}
	case http.MethodDelete:
	default:
		reject(405, "unavailable")
		return
	}
	c.mu.Lock()
	if c.pending {
		c.mu.Unlock()
		reject(409, "busy")
		return
	}
	c.pending, c.failed = true, false
	c.mu.Unlock()
	// Give Caddy time to deliver the confirmation before replacing its listener.
	w.WriteHeader(http.StatusAccepted)
	_ = json.NewEncoder(w).Encode(describeCertificate(c.host, cert, true))
	time.AfterFunc(500*time.Millisecond, func() { c.changes <- next })
}

func (c *tlsControl) listen() (net.Listener, error) {
	if err := os.Chmod(controlDir, 0755); err != nil {
		return nil, err
	}
	path := filepath.Join(controlDir, "control.sock")
	l, err := net.Listen("unix", path)
	if err != nil {
		return nil, err
	}
	if err := os.Chmod(path, 0660); err != nil {
		l.Close()
		return nil, err
	}
	srv := &http.Server{Handler: c, ReadTimeout: 8 * time.Second, WriteTimeout: 8 * time.Second, MaxHeaderBytes: 4096}
	go srv.Serve(l)
	return l, nil
}
