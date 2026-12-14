package main

import (
	"crypto/ed25519"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"math/big"
	"net"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"
)

func TestTLSCertificateStatus(t *testing.T) {
	const host = "panel.example"
	const ip = "192.0.2.10"
	expires := time.Now().Truncate(time.Second).Add(time.Hour)
	var serial int64
	issue := func(name string, ca bool, issuer *tls.Certificate) tls.Certificate {
		t.Helper()
		pub, key, err := ed25519.GenerateKey(rand.Reader)
		if err != nil {
			t.Fatal(err)
		}
		serial++
		template := &x509.Certificate{
			SerialNumber:          big.NewInt(serial),
			Subject:               pkix.Name{CommonName: name},
			NotBefore:             expires.Add(-2 * time.Hour),
			NotAfter:              expires,
			BasicConstraintsValid: true,
			IsCA:                  ca,
			KeyUsage:              x509.KeyUsageDigitalSignature,
		}
		if ca {
			template.KeyUsage = x509.KeyUsageCertSign
		} else {
			template.DNSNames = []string{host}
			template.IPAddresses = []net.IP{net.ParseIP(ip)}
			template.ExtKeyUsage = []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth}
		}
		parent, signer := template, key
		if issuer != nil {
			parent, signer = issuer.Leaf, issuer.PrivateKey.(ed25519.PrivateKey)
		}
		der, err := x509.CreateCertificate(rand.Reader, template, parent, pub, signer)
		if err != nil {
			t.Fatal(err)
		}
		leaf, err := x509.ParseCertificate(der)
		if err != nil {
			t.Fatal(err)
		}
		return tls.Certificate{Certificate: [][]byte{der}, PrivateKey: key, Leaf: leaf}
	}
	start := func(t *testing.T, cert tls.Certificate) *httptest.Server {
		t.Helper()
		server := httptest.NewUnstartedServer(http.NotFoundHandler())
		server.TLS = &tls.Config{Certificates: []tls.Certificate{cert}}
		server.StartTLS()
		t.Cleanup(server.Close)
		return server
	}
	productionCA := issue("Production issuer", true, nil)
	stagingCA := issue("(STAGING) Pseudo Plum E5", true, nil)
	production := issue(host, false, &productionCA)
	staging := issue(host, false, &stagingCA)
	selfSigned := issue(host, false, nil)
	trustedRoots := x509.NewCertPool()
	trustedRoots.AddCert(productionCA.Leaf)
	for _, tc := range []struct {
		name    string
		cert    tls.Certificate
		host    string
		status  string
		staging bool
	}{
		{"trusted", production, host, "trusted", false},
		{"hostname mismatch", production, "wrong.example", "untrusted", false},
		{"staging", staging, host, "untrusted", true},
		{"self-signed DNS", selfSigned, host, "self_signed", false},
		{"self-signed IP", selfSigned, ip, "self_signed", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			server := start(t, tc.cert)
			got := probeCertificate(server.Listener.Addr().String(), &tls.Config{
				ServerName: tc.host, RootCAs: trustedRoots, MinVersion: tls.VersionTLS12,
			})
			want := certificateInfo{expires: expires.Unix(), status: tc.status, staging: tc.staging}
			if got != want {
				t.Fatalf("certificate = %+v, want %+v", got, want)
			}
		})
	}

	t.Run("failed refresh clears the cached expiry", func(t *testing.T) {
		server := start(t, selfSigned)
		addr := server.Listener.Addr().String()
		var web webServer
		if got := web.certificate(addr, host); got.expires != expires.Unix() || got.status != "self_signed" {
			t.Fatalf("certificate before refresh = %+v", got)
		}
		server.Close()
		web.certCheck = time.Now().Add(-time.Minute)
		for i := 0; i < 2; i++ {
			if got := web.certificate(addr, host); got != (certificateInfo{status: "unknown"}) {
				t.Fatalf("certificate after failed refresh = %+v", got)
			}
		}
	})
}
