package main

import (
	"slices"
	"strings"
	"testing"
)

func TestDNSProcessIsolation(t *testing.T) {
	t.Setenv("WEB_PASSWORD", "unrelated")
	t.Setenv("ACME_EMAIL", "private@example.test")
	t.Setenv("AWG_DNS", "172.29.172.254")
	t.Setenv("DNS_FILTER_ENABLED", "true")
	dns := dnsProcess()
	cred := dns.SysProcAttr.Credential
	if cred == nil || cred.Uid == 0 || cred.Uid == 10001 || cred.Gid != dnsUser || len(cred.Groups) != 0 {
		t.Fatal("filter must have an isolated user and group")
	}
	if !slices.Contains(dns.Env, "AWG_DNS=172.29.172.254") || !slices.Contains(dns.Env, "DNS_FILTER_ENABLED=true") {
		t.Fatal("filter settings not passed")
	}
	for _, entry := range dns.Env {
		if strings.HasPrefix(entry, "WEB_") || strings.HasPrefix(entry, "ACME_") || strings.HasPrefix(entry, "AWG_PORT") {
			t.Fatal("unrelated setting exposed to filter")
		}
	}
}
