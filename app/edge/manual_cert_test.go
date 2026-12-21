package main

import (
	"bytes"
	"crypto"
	"crypto/ecdh"
	"crypto/ecdsa"
	"crypto/ed25519"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/rsa"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/pem"
	"net"
	"testing"
	"time"
)

func manualTestEC(t *testing.T) *ecdsa.PrivateKey {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	return key
}

func manualTestBlock(kind string, der []byte) []byte {
	return pem.EncodeToMemory(&pem.Block{Type: kind, Bytes: der})
}

func manualTestPKCS8(t *testing.T, key any) []byte {
	t.Helper()
	der, err := x509.MarshalPKCS8PrivateKey(key)
	if err != nil {
		t.Fatal(err)
	}
	return manualTestBlock("PRIVATE KEY", der)
}

func manualTestIssue(t *testing.T, template *x509.Certificate, key crypto.Signer) []byte {
	t.Helper()
	der, err := x509.CreateCertificate(rand.Reader, template, template, key.Public(), key)
	if err != nil {
		t.Fatal(err)
	}
	return manualTestBlock("CERTIFICATE", der)
}

func checkManualPair(t *testing.T, cert, key []byte, now time.Time, want string) {
	t.Helper()
	leaf, code := validateManual(cert, key, now)
	if code != want || (leaf == nil) != (want != "") {
		t.Fatalf("code %q, leaf present %t, want %q", code, leaf != nil, want)
	}
	if want == "" {
		// Caddy reads the certificate chain and key from the same file.
		bundle := bytes.Join([][]byte{bytes.TrimSpace(cert), bytes.TrimSpace(key)}, []byte("\n"))
		pair, err := tls.X509KeyPair(bundle, bundle)
		if err != nil || !bytes.Equal(leaf.Raw, pair.Certificate[0]) {
			t.Fatal("validated leaf does not match the TLS bundle")
		}
	}
}

func TestValidateManual(t *testing.T) {
	now := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	template := x509.Certificate{
		Subject:     pkix.Name{CommonName: "another.example.org"},
		NotBefore:   now.Add(-time.Hour),
		NotAfter:    now.Add(time.Hour),
		DNSNames:    []string{"other.example.net"},
		IPAddresses: []net.IP{net.ParseIP("192.0.2.1")},
	}
	ec := manualTestEC(t)
	key := manualTestPKCS8(t, ec)
	cert := manualTestIssue(t, &template, ec)
	ecDER, err := x509.MarshalECPrivateKey(ec)
	if err != nil {
		t.Fatal(err)
	}
	xkey, err := ecdh.X25519().GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	noSAN, client, ca, expired := template, template, template, template
	noSAN.DNSNames, noSAN.IPAddresses = nil, nil
	client.ExtKeyUsage = []x509.ExtKeyUsage{x509.ExtKeyUsageClientAuth}
	client.KeyUsage = x509.KeyUsageKeyEncipherment
	ca.IsCA, ca.BasicConstraintsValid = true, true
	expired.NotAfter = now.Add(-time.Minute)
	other := manualTestIssue(t, &expired, manualTestEC(t))
	encrypted := pem.EncodeToMemory(&pem.Block{
		Type:    "EC PRIVATE KEY",
		Headers: map[string]string{"Proc-Type": "4,ENCRYPTED"},
		Bytes:   ecDER,
	})
	join := func(parts ...[]byte) []byte { return bytes.Join(parts, nil) }
	pad := func(data []byte, size int) []byte { return join(data, bytes.Repeat([]byte(" "), size-len(data))) }
	for _, tc := range []struct {
		name      string
		cert, key []byte
		want      string
	}{
		{"unrelated DNS and IP SANs", cert, key, ""},
		{"no SAN", manualTestIssue(t, &noSAN, ec), key, ""},
		{"client usage", manualTestIssue(t, &client, ec), key, ""},
		{"CA leaf", manualTestIssue(t, &ca, ec), key, ""},
		{"unrelated expired extra certificate", join(cert, other), key, ""},
		{"unreadable extra certificate", join(cert, manualTestBlock("CERTIFICATE", []byte("bad"))), key, "invalid_chain"},
		{"SEC1", cert, manualTestBlock("EC PRIVATE KEY", ecDER), ""},
		{"CRLF", bytes.ReplaceAll(cert, []byte("\n"), []byte("\r\n")), bytes.TrimSpace(key), ""},
		{"exact limits", pad(cert, 128<<10), pad(key, 32<<10), ""},
		{"certificate too large", pad(cert, 128<<10+1), key, "too_large"},
		{"key too large", cert, pad(key, 32<<10+1), "too_large"},
		{"empty certificate", nil, key, "invalid_certificate"},
		{"invalid DER", manualTestBlock("CERTIFICATE", []byte("bad")), key, "invalid_certificate"},
		{"prefix", join([]byte("unexpected\n"), cert), key, "invalid_certificate"},
		{"skipped PEM", join([]byte("-----BEGIN CERTIFICATE-----\n!\n"), cert), key, "invalid_certificate"},
		{"suffix", join(cert, []byte("unexpected")), key, "invalid_chain"},
		{"mixed bundle", join(cert, key), key, "invalid_chain"},
		{"missing key", cert, nil, "invalid_key"},
		{"different key", cert, manualTestPKCS8(t, manualTestEC(t)), "key_mismatch"},
		{"two keys", cert, join(key, key), "invalid_key"},
		{"extra DER", cert, manualTestBlock("EC PRIVATE KEY", join(ecDER, ecDER)), "invalid_key"},
		{"key prefix", cert, join([]byte("bad\n"), key), "invalid_key"},
		{"key suffix", cert, join(key, []byte("bad")), "invalid_key"},
		{"encrypted PKCS8", cert, manualTestBlock("ENCRYPTED PRIVATE KEY", ecDER), "invalid_key"},
		{"encrypted SEC1", cert, encrypted, "invalid_key"},
		{"wrong label", cert, manualTestBlock("RSA PRIVATE KEY", ecDER), "invalid_key"},
		{"non-signing key", cert, manualTestPKCS8(t, xkey), "invalid_key"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			checkManualPair(t, tc.cert, tc.key, now, tc.want)
		})
	}
	checkManualPair(t, cert, key, template.NotBefore.Add(-time.Second), "invalid_dates")
	checkManualPair(t, cert, key, template.NotBefore, "")
	checkManualPair(t, cert, key, template.NotAfter, "invalid_dates")
}

func TestValidateManualSigners(t *testing.T) {
	now := time.Now()
	template := &x509.Certificate{NotBefore: now.Add(-time.Hour), NotAfter: now.Add(time.Hour)}
	// Keep the acceptance rules of tls.X509KeyPair, including RSA below 2048 bits.
	rsaKey, err := rsa.GenerateKey(rand.Reader, 1536)
	if err != nil {
		t.Fatal(err)
	}
	rsaCert := manualTestIssue(t, template, rsaKey)
	checkManualPair(t, rsaCert, manualTestBlock("RSA PRIVATE KEY", x509.MarshalPKCS1PrivateKey(rsaKey)), now, "")
	checkManualPair(t, rsaCert, manualTestPKCS8(t, rsaKey), now, "")
	_, edKey, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	checkManualPair(t, manualTestIssue(t, template, edKey), manualTestPKCS8(t, edKey), now, "")
}
