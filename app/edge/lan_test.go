package main

import (
	"crypto/tls"
	"crypto/x509"
	"encoding/json"
	"path/filepath"
	"reflect"
	"testing"
	"time"
)

func TestLocalCertificateLifecycle(t *testing.T) {
	now := time.Now().UTC().Truncate(time.Second)
	l := lanSite{ips: []string{"10.0.0.4", "192.168.10.8"}, pem: filepath.Join(t.TempDir(), "private", "lan.pem")}
	load := func(at time.Time) *x509.Certificate {
		t.Helper()
		if err := l.certificate(at); err != nil {
			t.Fatal(err)
		}
		pair, err := tls.LoadX509KeyPair(l.pem, l.pem)
		if err != nil {
			t.Fatal(err)
		}
		leaf, err := x509.ParseCertificate(pair.Certificate[0])
		if err != nil {
			t.Fatal(err)
		}
		if len(leaf.IPAddresses) != len(l.ips) || len(leaf.DNSNames) > 0 || !l.renew.Equal(leaf.NotAfter.Add(-30*24*time.Hour)) {
			t.Fatal("unexpected LAN certificate")
		}
		for _, ip := range l.ips {
			if err := leaf.VerifyHostname(ip); err != nil {
				t.Fatal(err)
			}
		}
		return leaf
	}
	first := load(now)
	if !load(now.Add(time.Hour)).Equal(first) {
		t.Fatal("unnecessary rotation")
	}
	l.ips[1] = "192.168.10.9"
	changed := load(now.Add(2 * time.Hour))
	if changed.Equal(first) || changed.VerifyHostname("192.168.10.8") == nil {
		t.Fatal("stale LAN certificate")
	}
	if load(l.renew).Equal(changed) {
		t.Fatal("LAN certificate did not renew")
	}
}

func TestLANPolicyOnlyMatchesLocalNoSNI(t *testing.T) {
	raw := []byte(`{"apps":{"http":{"servers":{"http":{"listen":[":80"]},"https":{"listen":[":443"],"automatic_https":{"ignore_loaded_certificates":true},"tls_connection_policies":[{"default_sni":"203.0.113.4"}]}}}}}`)
	ips := []string{"10.0.0.8", "192.168.1.40"}
	subnets := []string{"172.31.0.0/16"}
	data, err := lanPolicy(raw, ips, subnets)
	if err != nil {
		t.Fatal(err)
	}
	var doc object
	if err := json.Unmarshal([]byte(data), &doc); err != nil {
		t.Fatal(err)
	}
	servers := doc["apps"].(object)["http"].(object)["servers"].(object)
	if len(servers["http"].(object)) != 1 {
		t.Fatal("changed the ACME HTTP listener")
	}
	srv := servers["https"].(object)
	auto := srv["automatic_https"].(object)
	policies := srv["tls_connection_policies"].([]any)
	if !reflect.DeepEqual(auto["skip_certificates"], []any{ips[0], ips[1]}) || auto["ignore_loaded_certificates"] != true || len(policies) != 2 {
		t.Fatal("LAN addresses leaked into ACME or public settings lost")
	}
	local := policies[0].(object)
	match := local["match"].(object)
	peer := match["remote_ip"].(object)
	if !reflect.DeepEqual(match["sni"], []any{""}) || !reflect.DeepEqual(peer["not_ranges"], []any{subnets[0]}) || !reflect.DeepEqual(peer["ranges"], []any{"10.0.0.0/8", "172.16.0.0/12", "192.168.0.0/16"}) || local["default_sni"] != ips[0] || policies[1].(object)["default_sni"] != "203.0.113.4" {
		t.Fatal("incorrect no-SNI selection")
	}
	for _, invalid := range []string{"{", "{}", string(raw)} {
		if _, err := lanPolicy([]byte(invalid), nil, nil); err == nil {
			t.Fatal("accepted invalid configuration")
		}
	}
}

func TestPublicOnlyDoesNotNeedLocalFiles(t *testing.T) {
	s := testSite(t, "vpn.example.org", primaryCA)
	original := s.normal
	if err := s.configureLAN(nil, time.Now()); err != nil || s.normal != original || !s.lan.renew.IsZero() {
		t.Fatal("public-only configuration changed")
	}
}
