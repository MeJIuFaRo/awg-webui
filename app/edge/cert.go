package main

import (
	"bytes"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/pem"
	"errors"
	"net"
	"os"
	"path/filepath"
	"strings"
	"time"
)

func ensureFallback(path, host string, now time.Time, extraIPs ...string) (*x509.Certificate, error) {
	info, err := os.Lstat(path)
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return nil, err
	}
	// Never follow a symlink or reuse a key that may have been readable by others.
	if err == nil && info.Mode() == 0600 {
		data, err := os.ReadFile(path)
		if err != nil {
			return nil, err
		}
		if cert := reusableFallback(data, host, now, extraIPs...); cert != nil {
			return cert, nil
		}
	}

	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		return nil, err
	}
	template := &x509.Certificate{
		Subject:               pkix.Name{CommonName: host},
		NotBefore:             now.Add(-5 * time.Minute),
		NotAfter:              now.Add(365 * 24 * time.Hour),
		BasicConstraintsValid: true,
		KeyUsage:              x509.KeyUsageDigitalSignature,
		ExtKeyUsage:           []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
	}
	if ip := net.ParseIP(host); ip != nil {
		template.IPAddresses = []net.IP{ip}
	} else {
		template.DNSNames = []string{host}
	}
	for _, addr := range extraIPs {
		ip := net.ParseIP(addr)
		if ip == nil {
			return nil, errors.New("invalid additional IP address")
		}
		template.IPAddresses = append(template.IPAddresses, ip)
	}
	der, err := x509.CreateCertificate(rand.Reader, template, template, &key.PublicKey, key)
	if err != nil {
		return nil, err
	}
	cert, err := x509.ParseCertificate(der)
	if err != nil {
		return nil, err
	}
	keyDER, err := x509.MarshalPKCS8PrivateKey(key)
	if err != nil {
		return nil, err
	}
	if err := saveFallback(path, der, keyDER); err != nil {
		return nil, err
	}
	return cert, nil
}

func reusableFallback(data []byte, host string, now time.Time, extraIPs ...string) *x509.Certificate {
	pair, err := tls.X509KeyPair(data, data)
	if err != nil || len(pair.Certificate) != 1 {
		return nil
	}
	cert, err := x509.ParseCertificate(pair.Certificate[0])
	if err != nil || now.Before(cert.NotBefore) || cert.NotAfter.Sub(now) <= 30*24*time.Hour {
		return nil
	}
	key, ok := pair.PrivateKey.(*ecdsa.PrivateKey)
	if !ok || key.Curve != elliptic.P256() || cert.IsCA || cert.KeyUsage != x509.KeyUsageDigitalSignature ||
		len(cert.ExtKeyUsage) != 1 || cert.ExtKeyUsage[0] != x509.ExtKeyUsageServerAuth ||
		!bytes.Equal(cert.RawIssuer, cert.RawSubject) ||
		cert.CheckSignature(cert.SignatureAlgorithm, cert.RawTBSCertificate, cert.Signature) != nil {
		return nil
	}
	if ip := net.ParseIP(host); ip != nil {
		if len(cert.DNSNames) != 0 || len(cert.IPAddresses) != 1+len(extraIPs) || !cert.IPAddresses[0].Equal(ip) {
			return nil
		}
		for i, addr := range extraIPs {
			if !cert.IPAddresses[i+1].Equal(net.ParseIP(addr)) {
				return nil
			}
		}
	} else if len(cert.IPAddresses) != 0 || len(cert.DNSNames) != 1 || !strings.EqualFold(cert.DNSNames[0], host) {
		return nil
	}
	return cert
}

// Publish both PEM blocks together so a reader never sees mismatched generations.
func saveFallback(path string, der, keyDER []byte) error {
	f, err := os.CreateTemp(filepath.Dir(path), ".fallback-*")
	if err != nil {
		return err
	}
	defer os.Remove(f.Name())
	if err = pem.Encode(f, &pem.Block{Type: "CERTIFICATE", Bytes: der}); err == nil {
		err = pem.Encode(f, &pem.Block{Type: "PRIVATE KEY", Bytes: keyDER})
	}
	if err == nil {
		err = f.Sync()
	}
	if err = errors.Join(err, f.Close()); err != nil {
		return err
	}
	return os.Rename(f.Name(), path)
}
