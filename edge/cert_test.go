package main

import (
	"bytes"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/tls"
	"crypto/x509"
	"net"
	"os"
	"path/filepath"
	"testing"
	"time"
)

func checkedFallback(t *testing.T, path, host string, now time.Time) *x509.Certificate {
	t.Helper()
	cert, err := ensureFallback(path, host, now)
	if err != nil {
		t.Fatal(err)
	}
	info, err := os.Lstat(path)
	if err != nil {
		t.Fatal(err)
	}
	if info.Mode() != 0600 {
		t.Fatalf("unexpected PEM mode %v", info.Mode())
	}
	pair, err := tls.LoadX509KeyPair(path, path)
	if err != nil {
		t.Fatal(err)
	}
	if len(pair.Certificate) != 1 || !bytes.Equal(cert.Raw, pair.Certificate[0]) {
		t.Fatal("returned leaf does not match the stored certificate")
	}
	if err := cert.VerifyHostname(host); err != nil {
		t.Fatal(err)
	}
	if now.Before(cert.NotBefore) || !now.Before(cert.NotAfter) {
		t.Fatal("fallback is not currently valid")
	}
	return cert
}

func TestFallbackCertificate(t *testing.T) {
	now := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	for _, host := range []string{"panel.example.org", "1.1.1.1"} {
		t.Run(host, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "fallback.pem")
			cert := checkedFallback(t, path, host, now)
			if ip := net.ParseIP(host); ip != nil {
				if len(cert.DNSNames) != 0 || len(cert.IPAddresses) != 1 || !cert.IPAddresses[0].Equal(ip) {
					t.Fatal("expected only an IP address SAN")
				}
			} else if len(cert.IPAddresses) != 0 || len(cert.DNSNames) != 1 || cert.DNSNames[0] != host {
				t.Fatal("expected only a DNS SAN")
			}
			if pub, ok := cert.PublicKey.(*ecdsa.PublicKey); !ok || pub.Curve != elliptic.P256() {
				t.Fatal("expected ECDSA P-256")
			}
			if cert.IsCA || len(cert.ExtKeyUsage) != 1 || cert.ExtKeyUsage[0] != x509.ExtKeyUsageServerAuth {
				t.Fatal("expected a server authentication leaf")
			}
			if err := cert.CheckSignature(cert.SignatureAlgorithm, cert.RawTBSCertificate, cert.Signature); err != nil {
				t.Fatal(err)
			}
			if !cert.NotAfter.Equal(now.Add(365 * 24 * time.Hour)) {
				t.Fatalf("unexpected expiry %v", cert.NotAfter)
			}
			restart := cert.NotAfter.Add(-30*24*time.Hour - time.Second)
			if !cert.Equal(checkedFallback(t, path, host, restart)) {
				t.Fatal("valid certificate changed on restart")
			}
		})
	}
}

func TestFallbackReplacement(t *testing.T) {
	const host = "panel.example.org"
	const day = 24 * time.Hour
	now := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	for _, tc := range []struct {
		name, host string
		elapsed    time.Duration
		damage     func(string) error
	}{
		{"missing", host, 0, os.Remove},
		{"corrupt", host, 0, func(path string) error { return os.WriteFile(path, []byte("broken"), 0600) }},
		{"exposed key", host, 0, func(path string) error { return os.Chmod(path, 0644) }},
		{"different domain", "other.example.org", 0, nil},
		{"switch to IP", "1.1.1.1", 0, nil},
		{"not yet valid", host, -day, nil},
		{"renewal boundary", host, 335 * day, nil},
		{"expired", host, 366 * day, nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "fallback.pem")
			first := checkedFallback(t, path, host, now)
			if tc.damage != nil {
				if err := tc.damage(path); err != nil {
					t.Fatal(err)
				}
			}
			next := checkedFallback(t, path, tc.host, now.Add(tc.elapsed))
			if first.Equal(next) || bytes.Equal(first.RawSubjectPublicKeyInfo, next.RawSubjectPublicKeyInfo) {
				t.Fatal("expected a replacement certificate and key")
			}
		})
	}
}
