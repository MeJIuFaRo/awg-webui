package main

import (
	"bytes"
	"crypto"
	"crypto/tls"
	"crypto/x509"
	"encoding/asn1"
	"encoding/pem"
	"time"
)

const (
	manualCertPEMLimit = 128 << 10
	manualKeyPEMLimit  = 32 << 10
)

// pem.Decode can skip arbitrary text and malformed blocks before a valid one.
// Only whitespace may precede the block it actually decoded.
func manualPEMBlock(data []byte) (*pem.Block, []byte) {
	block, rest := pem.Decode(data)
	if block == nil || len(block.Headers) != 0 {
		return nil, nil
	}
	start := bytes.LastIndex(data[:len(data)-len(rest)], []byte("-----BEGIN "))
	if start < 0 || len(bytes.Trim(data[:start], " \t\r\n")) != 0 {
		return nil, nil
	}
	return block, bytes.TrimRight(rest, " \t\r\n")
}

func validManualKey(data []byte) bool {
	block, rest := manualPEMBlock(data)
	if block == nil || len(rest) != 0 {
		return false
	}
	// Some of the key parsers accept trailing DER after the first object.
	var der asn1.RawValue
	if tail, err := asn1.Unmarshal(block.Bytes, &der); err != nil || len(tail) != 0 {
		return false
	}
	var err error
	switch block.Type {
	case "PRIVATE KEY":
		key, err := x509.ParsePKCS8PrivateKey(block.Bytes)
		_, signer := key.(crypto.Signer)
		return err == nil && signer
	case "RSA PRIVATE KEY":
		_, err = x509.ParsePKCS1PrivateKey(block.Bytes)
	case "EC PRIVATE KEY":
		_, err = x509.ParseECPrivateKey(block.Bytes)
	default:
		return false
	}
	return err == nil
}

func validateManual(certPEM, keyPEM []byte, now time.Time) (*x509.Certificate, string) {
	if len(certPEM) > manualCertPEMLimit || len(keyPEM) > manualKeyPEMLimit {
		return nil, "too_large"
	}
	// Only the first certificate is checked for validity and key ownership.
	// Additional certificates just need to be readable by the TLS server.
	var leaf *x509.Certificate
	code := "invalid_certificate"
	data := certPEM
	for {
		block, rest := manualPEMBlock(data)
		if block == nil || block.Type != "CERTIFICATE" {
			return nil, code
		}
		cert, err := x509.ParseCertificate(block.Bytes)
		if err != nil {
			return nil, code
		}
		if leaf == nil {
			leaf = cert
		}
		if len(rest) == 0 {
			break
		}
		data, code = rest, "invalid_chain"
	}
	if now.Before(leaf.NotBefore) || !now.Before(leaf.NotAfter) {
		return nil, "invalid_dates"
	}
	if !validManualKey(keyPEM) {
		return nil, "invalid_key"
	}
	if _, err := tls.X509KeyPair(certPEM, keyPEM); err != nil {
		return nil, "key_mismatch"
	}
	return leaf, ""
}
