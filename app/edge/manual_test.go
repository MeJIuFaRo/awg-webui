package main

import (
	"bytes"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"strings"
	"testing"
	"time"
)

func TestManualCertificateControl(t *testing.T) {
	now := time.Now().UTC().Truncate(time.Second)
	host := "vpn.example.org"
	s := testSite(t, host, primaryCA)
	ctl := &tlsControl{host: host, changes: make(chan *manualPair, 1)}
	key := manualTestEC(t)
	cert := manualTestIssue(t, &x509.Certificate{
		Subject: pkix.Name{CommonName: "another.example.net"}, NotBefore: now.Add(-time.Hour), NotAfter: now.Add(time.Hour),
	}, key)
	put := func(secret []byte, want int) {
		t.Helper()
		data, err := json.Marshal(object{"certificate": string(cert), "privateKey": string(secret)})
		if err != nil {
			t.Fatal(err)
		}
		w := httptest.NewRecorder()
		ctl.ServeHTTP(w, httptest.NewRequest(http.MethodPut, "/certificate", bytes.NewReader(data)))
		if w.Code != want || strings.Contains(w.Body.String(), "PRIVATE KEY") {
			t.Fatalf("unexpected certificate response, status %d", w.Code)
		}
	}
	put(manualTestPKCS8(t, manualTestEC(t)), 400)
	if ctl.pending {
		t.Fatal("invalid key queued")
	}
	put(manualTestPKCS8(t, key), 202)
	put(manualTestPKCS8(t, key), 409)
	select {
	case pair := <-ctl.changes:
		if err := writePair(s.manualPath(), pair.data); err != nil {
			t.Fatal(err)
		}
		ctl.finish(pair.leaf, false)
		s.host = "192.0.2.58"
		if stored := s.storedPair(now); stored == nil || !stored.leaf.Equal(pair.leaf) {
			t.Fatal("stored certificate was lost on change of address")
		}
		if s.storedPair(pair.leaf.NotAfter) != nil {
			t.Fatal("expired certificate remained active")
		}
		w := httptest.NewRecorder()
		ctl.ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/certificate", nil))
		var metadata object
		if err := json.Unmarshal(w.Body.Bytes(), &metadata); err != nil || len(metadata) != 5 ||
			metadata["mode"] != "manual" || metadata["pending"] != false || metadata["fingerprint"] == nil {
			t.Fatal("unexpected public certificate metadata")
		}
		if err := os.Chmod(s.manualPath(), 0644); err != nil {
			t.Fatal(err)
		}
		if s.storedPair(now) != nil {
			t.Fatal("accepted a world-readable key")
		}
	case <-time.After(3 * time.Second):
		t.Fatal("missing certificate request")
	}
}

func TestManualConfigKeepsLANAndDisablesOnlyExternalIssuance(t *testing.T) {
	if _, err := exec.LookPath("caddy"); err != nil {
		t.Skip("Caddy is not available for adapter validation")
	}
	for _, ips := range [][]string{nil, {"10.0.0.8"}} {
		s := testSite(t, "vpn.example.org", primaryCA)
		if err := s.prepareConfigs(ips, time.Now()); err != nil {
			t.Fatal(err)
		}
		cfg, err := s.manualConfig(s.manualPath())
		if err != nil || strings.Contains(cfg, s.pem) || !strings.Contains(cfg, s.manualPath()) ||
			!strings.Contains(cfg, `"disable_certificates":true`) || !strings.Contains(cfg, "127.0.0.1:8080") ||
			strings.Contains(cfg, "web:8080") || strings.Contains(s.normal, `"disable_certificates":true`) {
			t.Fatal("manual TLS must use the chosen key and preserve automatic mode for later")
		}
		if len(ips) != 0 && !strings.Contains(cfg, s.lan.pem) {
			t.Fatal("missing LAN certificate")
		}
	}
}
