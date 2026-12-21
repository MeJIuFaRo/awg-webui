package main

import (
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/pem"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func testSite(t *testing.T, host, ca string) site {
	t.Helper()
	cfg := `{
 admin off
 auto_https disable_redirects
 servers {
  protocols h1 h2
 }
}
:80 {
 respond 404
}
https://` + host + ` {
 tls {
  issuer acme {
   dir https://` + ca + `/directory
   disable_tlsalpn_challenge
  }
 }
 reverse_proxy web:8080
}
`
	s, err := newSite(t.TempDir(), host, cfg)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(s.backupConfig, "ignore_loaded_certs") || !strings.Contains(s.backupConfig, "issuer acme") ||
		!strings.Contains(s.backupConfig, "tls "+s.pem+" "+s.pem+" {") || strings.Contains(s.normal, s.pem) {
		t.Fatal("fallback must keep ACME running and normal mode must not pin the fallback")
	}
	return s
}

func TestConfigBoundaries(t *testing.T) {
	for _, host := range []string{"vpn.example.org", "8.8.8.8"} {
		for _, ca := range []string{primaryCA, stagingCA} {
			s := testSite(t, host, ca)
			if s.staging != (ca == stagingCA) || !strings.HasSuffix(s.managed, "/"+ca+"-directory/"+host+"/"+host) {
				t.Fatal("wrong ACME cache")
			}
			if _, err := newSite(t.TempDir(), "../other", s.normal); err == nil {
				t.Fatal("unsafe host")
			}
		}
	}
}

func stagePair(t *testing.T, s site, now time.Time) *x509.Certificate {
	t.Helper()
	caKey, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	ca := &x509.Certificate{Subject: pkix.Name{CommonName: "(STAGING) test CA"}, BasicConstraintsValid: true, IsCA: true, KeyUsage: x509.KeyUsageCertSign}
	template := &x509.Certificate{DNSNames: []string{s.host}, NotBefore: now.Add(-time.Hour), NotAfter: now.Add(time.Hour)}
	der, err := x509.CreateCertificate(rand.Reader, template, ca, &key.PublicKey, caKey)
	if err != nil {
		t.Fatal(err)
	}
	keyDER, err := x509.MarshalPKCS8PrivateKey(key)
	if err != nil {
		t.Fatal(err)
	}
	if err = os.MkdirAll(filepath.Dir(s.managed), 0700); err != nil {
		t.Fatal(err)
	}
	if err = os.WriteFile(s.managed+".crt", pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der}), 0600); err != nil {
		t.Fatal(err)
	}
	if err = os.WriteFile(s.managed+".key", pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: keyDER}), 0600); err != nil {
		t.Fatal(err)
	}
	leaf, err := x509.ParseCertificate(der)
	if err != nil {
		t.Fatal(err)
	}
	return leaf
}

func TestReturnToAutoHonoursFallbackRenewalBoundary(t *testing.T) {
	now := time.Now().Truncate(time.Second)
	s := testSite(t, "vpn.example.org", primaryCA)
	if err := os.MkdirAll(filepath.Dir(s.pem), 0700); err != nil {
		t.Fatal(err)
	}
	live := checkedFallback(t, s.pem, s.host, now.Add(-333*24*time.Hour))
	renew := live.NotAfter.Add(-30 * 24 * time.Hour)
	m := monitor{site: s, refresh: now.Add(7 * 24 * time.Hour)}
	probe := func(time.Time) (*x509.Certificate, bool) { return live, false }
	if next, err := m.check(now, probe); err != nil || next != "" {
		t.Fatalf("unexpected restart before renewal: %v", err)
	}
	if next, err := m.check(renew, probe); err != nil || next != s.backupConfig {
		t.Fatalf("did not rotate the reused fallback in time: %v", err)
	}
}

func TestMonitorChecksServedCertificateAndRecovers(t *testing.T) {
	now := time.Now().Truncate(time.Second)
	s := testSite(t, "vpn.example.org", stagingCA)
	m := monitor{site: s, nextCheck: now.Add(initialWait)}
	var live *x509.Certificate
	trusted := false
	check := func(at time.Time, want string) {
		t.Helper()
		got, err := m.check(at, func(time.Time) (*x509.Certificate, bool) { return live, trusted })
		if err != nil {
			t.Fatal(err)
		}
		if got != want {
			t.Fatal("unexpected TLS mode change")
		}
	}
	check(now, "")
	now = now.Add(initialWait)
	check(now, s.backupConfig)
	check(now.Add(pollInterval), s.backupConfig) // First switch was not applied.
	live = checkedFallback(t, s.pem, s.host, now)
	check(now.Add(2*pollInterval), "")
	issued := stagePair(t, s, now)
	check(now.Add(3*pollInterval), "") // Partial write.
	for _, raw := range []string{"[]", "{", "null", "{}"} {
		if err := os.WriteFile(s.managed+".json", []byte(raw), 0600); err != nil {
			t.Fatal(err)
		}
		if s.managedReady(now) != (raw == "{}") {
			t.Fatal("bad metadata check")
		}
	}
	if s.managedReady(now.Add(time.Hour)) || s.managedReady(now.Add(-2*time.Hour)) {
		t.Fatal("accepted out-of-date certificate")
	}
	production := s
	production.staging = false
	if production.managedReady(now) {
		t.Fatal("accepted untrusted staging chain in production")
	}
	check(now.Add(20*time.Second), s.normal)
	check(now.Add(25*time.Second), "") // Caddy still presents fallback.
	check(now.Add(80*time.Second), s.normal)
	live, trusted = issued, true
	check(now.Add(85*time.Second), "")
	live, trusted = nil, false
	check(now.Add(7*time.Minute), "") // One timeout with a valid pair on disk.
	live, trusted = issued, true
	check(now.Add(7*time.Minute+pollInterval), "")
	live, trusted = nil, false
	check(now.Add(13*time.Minute), "")
	check(now.Add(13*time.Minute+pollInterval), s.backupConfig)
	live, trusted = issued, true
	check(now.Add(14*time.Minute), "")
	if err := os.Remove(s.managed + ".key"); err != nil {
		t.Fatal(err)
	}
	check(now.Add(20*time.Minute), "") // A failed renewal does not displace a valid cert.
	trusted = false
	check(issued.NotAfter, s.backupConfig)
}
