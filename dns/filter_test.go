package main

import (
	"fmt"
	"net/netip"
	"strings"
	"testing"

	"github.com/miekg/dns"
)

func testList(t *testing.T, name, text string) source {
	t.Helper()
	data, count, err := normalize(text, "")
	if err != nil {
		t.Fatal(err)
	}
	return source{ID: name, Name: name, Enabled: true, Count: count, Digest: digest(data), body: data}
}

func TestDNSFilters(t *testing.T) {
	lists := []source{
		testList(t, "a", `
! plain domain
bare.example
0.0.0.0 first.example second.example # aliases
:: v6.example
||ad.example^
||priority.example^$important
||strong.example^$important
||off.example^
||type.example^$dnstype=AAAA
||client.example^$client=10.1.1.5
`),
		testList(t, "b", `
@@||ok.ad.example^
@@||priority.example^
@@||strong.example^$important
||off.example^$badfilter
`),
	}
	engine, err := compileLists(lists)
	if err != nil {
		t.Fatal(err)
	}
	state := &snapshot{engine: engine, cfg: config{Lists: lists}}
	for _, tt := range []struct {
		host    string
		kind    uint16
		blocked bool
		list    string
	}{
		{"bare.example", dns.TypeA, true, "a"},
		{"sub.bare.example", dns.TypeA, false, ""},
		{"first.example", dns.TypeA, true, "a"},
		{"second.example", dns.TypeAAAA, true, "a"},
		{"v6.example", dns.TypeA, true, "a"},
		{"a.ad.example", dns.TypeA, true, "a"},
		{"ok.ad.example", dns.TypeA, false, "b"},
		{"priority.example", dns.TypeA, true, "a"},
		{"strong.example", dns.TypeA, false, "b"},
		{"off.example", dns.TypeA, false, ""},
		{"type.example", dns.TypeA, false, ""},
		{"type.example", dns.TypeAAAA, true, "a"},
		{"client.example", dns.TypeA, true, "a"},
	} {
		blocked, list := state.match(tt.host, tt.kind, netip.MustParseAddr("10.1.1.5"))
		if blocked != tt.blocked || list != tt.list {
			t.Errorf("%s %d: blocked=%v list=%q", tt.host, tt.kind, blocked, list)
		}
	}
	if blocked, _ := state.match("client.example", dns.TypeA, netip.MustParseAddr("10.1.1.6")); blocked {
		t.Error("$client matched another address")
	}
}

func TestSourceValidation(t *testing.T) {
	steven := "# Title: StevenBlack/hosts\n# Number of unique domains: 2\n127.0.0.1 localhost\n0.0.0.0 0.0.0.0\n0.0.0.0 a.example\n0.0.0.0 b.example\n"
	adguard := "! Title: AdGuard DNS filter\n||ads.example^\n"
	for _, tt := range []struct {
		text, origin string
		count        int
	}{
		{steven, stevenURL, 2},
		{strings.TrimSuffix(steven, "0.0.0.0 b.example\n"), stevenURL, 0},
		{adguard, adguardURL, 1},
		{adguard + "<html>", adguardURL, 0},
		{adguard + "@@<html>", adguardURL, 0},
		{adguard + "@@", adguardURL, 0},
		{adguard + "not a rule", adguardURL, 0},
		{"! Title: AdGuard DNS filter\nexample.org##.banner\n", adguardURL, 0},
		{"! Title: AdGuard DNS filter\n||x.example^$badoption\n", adguardURL, 0},
		{"||foo.example^\n", adguardURL, 0},
		{"\ufeff# header\r\nfoo.example\r\n", "", 1},
		{"foo.example\n\x00bar.example", "", 0},
		{"<!doctype html>\n<body>error</body>", "", 0},
		{"# empty", "", 0},
		{"foo.example\nserver is down", "", 0},
		{"127.0.0.1", "", 0},
		{"||x.example^$badoption", "", 0},
	} {
		_, count, err := normalize(tt.text, tt.origin)
		if count != tt.count || (err == nil) != (tt.count > 0) {
			t.Errorf("normalize(%q): count=%d, err=%v", tt.text, count, err)
		}
	}
}

func TestAdGuardPartialPatterns(t *testing.T) {
	const header = "! Title: AdGuard DNS filter\n"
	const common = ".n.2.1.js^\n.3.n.2.1.l50.js\n.3.n.2.2.l30.js\n-ad123-\n.stape.net\n" +
		"||ads.example^\n@@||ok.ads.example^\nexample.org##.banner\n"
	for _, sample := range []struct {
		origin string
		body   string
	}{
		{adguardURL, header + common + "||foo.example^$badoption\n"},
		{"https://example.com/copy.txt", header + common},
		{"", common},
	} {
		body, count, err := normalize(sample.body, sample.origin)
		if err != nil || count != 7 || strings.Contains(body, "banner") || strings.Contains(body, "badoption") {
			t.Fatalf("origin=%q count=%d err=%v normalized=%q", sample.origin, count, err, body)
		}
		lists := []source{{ID: "test", Name: "test", Enabled: true, Count: count, body: body}}
		engine, err := compileLists(lists)
		if err != nil || engine == nil || engine.RulesCount != count {
			t.Fatalf("origin=%q: engine count differs from accepted rules, err=%v", sample.origin, err)
		}
		state := &snapshot{engine: engine, cfg: config{Lists: lists}}
		for name, want := range map[string]bool{
			"ads.example": true, "ok.ads.example": false, "example.org": false,
			"sub.stape.net": true, "a.3.n.2.1.l50.js": true,
		} {
			if got, _ := state.match(name, dns.TypeA, netip.Addr{}); got != want {
				t.Errorf("origin=%q: %q blocked=%v, want %v", sample.origin, name, got, want)
			}
		}
	}
}

func TestPublicDownloadOnly(t *testing.T) {
	for _, raw := range []string{
		"127.0.0.1", "10.1.2.3", "172.29.172.254", "192.168.9.9", "169.254.169.254",
		"100.64.0.1", "192.0.2.2", "198.18.0.9", "224.1.2.3", "255.255.255.255", "0.0.0.0",
		"::1", "::ffff:10.0.0.1", "fc00::1", "fe80::1", "64:ff9b::a00:1", "2002:7f00:1::",
	} {
		addr := netip.MustParseAddr(raw)
		if publicIP(addr) {
			t.Errorf("IP accepted: %s", raw)
		}
		if addr.Is6() {
			raw = "[" + raw + "]"
		}
		if validURL(fmt.Sprintf("https://%s/filter.txt", raw)) == nil {
			t.Errorf("URL accepted: %s", raw)
		}
	}
	for _, raw := range []string{
		"file:///tmp/lists", "https://login:password@example.com",
		"http://localhost", "https://example.com:8080/", "http://service.local/",
	} {
		if validURL(raw) == nil {
			t.Errorf("unexpected valid URL: %s", raw)
		}
	}
	for _, raw := range []string{adguardURL, stevenURL, "https://1.1.1.1/filters.txt"} {
		if err := validURL(raw); err != nil {
			t.Errorf("%s: %v", raw, err)
		}
	}
}
