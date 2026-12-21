package main

import (
	"crypto/tls"
	"crypto/x509"
	"encoding/json"
	"os/exec"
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
	data, err := serverPolicies(raw, ips, subnets)
	if err != nil {
		t.Fatal(err)
	}
	var doc object
	if err := json.Unmarshal([]byte(data), &doc); err != nil {
		t.Fatal(err)
	}
	servers := doc["apps"].(object)["http"].(object)["servers"].(object)
	httpAuto, _ := servers["http"].(object)["automatic_https"].(object)
	if httpAuto["disable"] != true {
		t.Fatal("missing explicit disable on HTTP")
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
	for _, invalid := range []string{"{", "{}", `{"apps":{"http":{"servers":{"both":{"listen":[":80",":443"]}}}}}`} {
		if _, err := serverPolicies([]byte(invalid), nil, nil); err == nil {
			t.Fatal("accepted invalid configuration")
		}
	}
}

func TestCaddyAutomaticHTTPSOnlyOnTLSListener(t *testing.T) {
	if _, err := exec.LookPath("caddy"); err != nil {
		t.Skip("Caddy is not available for adapter validation")
	}
	for _, ips := range [][]string{nil, {"10.0.0.8"}} {
		s := testSite(t, "vpn.example.org", primaryCA)
		if err := s.prepareConfigs(ips, time.Now()); err != nil {
			t.Fatal(err)
		}
		if len(ips) == 0 && (s.lan.pem != "" || !s.lan.renew.IsZero()) {
			t.Fatal("public-only configuration should not need LAN certificates")
		}
		for _, cfg := range []string{s.normal, s.backupConfig} {
			var doc object
			if err := json.Unmarshal([]byte(cfg), &doc); err != nil {
				t.Fatal(err)
			}
			if doc["admin"].(object)["disabled"] != true {
				t.Fatal("Caddy admin API must stay disabled")
			}
			servers := doc["apps"].(object)["http"].(object)["servers"].(object)
			listeners := map[string]object{}
			for _, entry := range servers {
				srv := entry.(object)
				listeners[srv["listen"].([]any)[0].(string)] = srv
			}
			plain, secure := listeners[":80"], listeners[":443"]
			httpAuto, _ := plain["automatic_https"].(object)
			tlsAuto, _ := secure["automatic_https"].(object)
			if httpAuto["disable"] != true || plain["routes"] == nil {
				t.Fatal("expected an explicit HTTP-only listener with its routes intact")
			}
			if tlsAuto["disable"] == true || tlsAuto["disable_certificates"] == true ||
				tlsAuto["ignore_loaded_certificates"] != true || tlsAuto["disable_redirects"] != true {
				t.Fatal("managed HTTPS must stay enabled, including in fallback mode")
			}
			// A public-only site can use Caddy's default TLS connection policy.
			tlsApp := doc["apps"].(object)["tls"].(object)
			policies := tlsApp["automation"].(object)["policies"].([]any)
			found := false
			for _, policy := range policies {
				issuers, _ := policy.(object)["issuers"].([]any)
				for _, item := range issuers {
					issuer := item.(object)
					if issuer["module"] == "acme" && issuer["ca"] == "https://"+primaryCA+"/directory" {
						found = true
					}
				}
			}
			if !found {
				t.Fatal("missing original ACME issuer")
			}
		}
	}
}
