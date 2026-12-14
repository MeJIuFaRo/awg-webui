package main

import (
	"context"
	"errors"
	"fmt"
	"net"
	"net/netip"
	"sync/atomic"
	"testing"
	"time"

	"github.com/miekg/dns"
)

func TestDomainRules(t *testing.T) {
	for _, tt := range []struct {
		domain     string
		subdomains bool
		exact, sub bool
	}{
		{"example.org", false, true, false},
		{"example.org", true, true, true},
		{"*.example.org", false, false, true},
		{"*.example.org", true, false, true},
	} {
		r := rule{Enabled: true, Domain: tt.domain, Subdomains: tt.subdomains}
		if r.matches("example.org") != tt.exact || r.matches("a.b.example.org") != tt.sub ||
			r.matches("badexample.org") || r.matches("example.org.test") {
			t.Errorf("incorrect suffix matching: %+v", tt)
		}
		r.Enabled = false
		if r.matches("example.org") || r.matches("a.b.example.org") {
			t.Error("disabled route matched")
		}
	}
}

func TestUpstreamSyntax(t *testing.T) {
	for _, raw := range []string{
		"udp://1.1.1.1", "tcp://[2606:4700:4700::1111]", "tls://dns.example",
		"https://dns.example/dns-query?bootstrap=1.1.1.1", "quic://dns.example:853",
	} {
		server, err := newUpstream(raw, "172.29.172.254")
		if err != nil {
			t.Errorf("rejected %s: %v", raw, err)
			continue
		}
		_ = server.Close()
	}
	for _, raw := range []string{
		"ftp://example.org", "udp://host.example", "tcp://127.0.0.1:01053", "tcp://1.1.1.1:65536",
		"tcp://1.1.1.1:0", "udp://0.0.0.0", "tls://user:pass@dns.example",
		"https://dns.example/dns-query?bootstrap=bad", "https://dns.example/?other=true",
	} {
		if server, err := newUpstream(raw, "172.29.172.254"); err == nil {
			_ = server.Close()
			t.Errorf("accepted %s", raw)
		}
	}
}

func testUpstream(t *testing.T, network string, rcode int, calls *atomic.Int32) string {
	t.Helper()
	handler := dns.HandlerFunc(func(w dns.ResponseWriter, m *dns.Msg) {
		calls.Add(1)
		r := reply(m, rcode)
		if rcode == dns.RcodeSuccess {
			r.Answer = []dns.RR{&dns.A{
				Hdr: dns.RR_Header{Name: m.Question[0].Name, Rrtype: dns.TypeA, Class: dns.ClassINET, Ttl: 60},
				A:   net.IPv4(192, 0, 2, 1),
			}}
		}
		_ = w.WriteMsg(r)
	})
	srv := &dns.Server{Handler: handler}
	var err error
	var address string
	if network == "tcp" {
		srv.Listener, err = net.Listen("tcp4", "127.0.0.1:0")
		if err != nil {
			t.Fatal(err)
		}
		address = srv.Listener.Addr().String()
	} else {
		srv.PacketConn, err = net.ListenPacket("udp4", "127.0.0.1:0")
		if err != nil {
			t.Fatal(err)
		}
		address = srv.PacketConn.LocalAddr().String()
	}
	go func() { _ = srv.ActivateAndServe() }()
	t.Cleanup(func() { _ = srv.Shutdown() })
	return network + "://" + address
}

type trapUpstream struct{ calls atomic.Int32 }

func (t *trapUpstream) ExchangeContext(context.Context, []byte) (*[]byte, error) {
	t.calls.Add(1)
	return nil, errors.New("unexpected fallback")
}

func (*trapUpstream) Close() error { return nil }

func TestRoutingFallbackAndFiltering(t *testing.T) {
	var failures, successes atomic.Int32
	bad := testUpstream(t, "udp", dns.RcodeServerFailure, &failures)
	good := testUpstream(t, "tcp", dns.RcodeSuccess, &successes)
	s := testService(t, t.TempDir())
	h := s.control()
	request(t, h, "PUT", apiRoot+"/rules", fmt.Sprintf(`{"rules":[
		{"domain":"example","enabled":false,"subdomains":true,"upstreams":[%q]},
		{"domain":"failed.example","upstreams":[%q]},
		{"domain":"*.example","upstreams":[%q,%q]},
		{"domain":"a.example","upstreams":[%q]}]}`, good, bad, bad, good, bad), 200)
	router := s.current().router
	_ = router.servers[router.fallback].Close()
	trap := new(trapUpstream)
	router.servers[router.fallback] = trap
	request(t, h, "POST", apiRoot+"/lists", `{"name":"filter","text":"block.example"}`, 200)
	request(t, h, "PATCH", apiRoot, `{"enabled":true}`, 200)
	request(t, h, "PUT", "/exemptions", `{"ips":["10.1.1.1"]}`, 200)
	run := func(host, ip string) result {
		t.Helper()
		out, err := s.check(t.Context(), checkRequest{IP: ip, Domain: host, Type: "A"})
		if err != nil {
			t.Fatal(err)
		}
		return out
	}
	if got := run("failed.example", "10.1.1.1"); got.Rcode != "SERVFAIL" || successes.Load() != 0 || trap.calls.Load() != 0 {
		t.Fatalf("failed route leaked to another resolver: %+v", got)
	}
	if got := run("a.example", "10.1.1.1"); got.Rcode != "NOERROR" || got.Rule != "*.example" ||
		got.Upstream != good || got.Filtered || got.Cached || len(got.Answers) != 1 {
		t.Fatalf("first active route or backup not used: %+v", got)
	}
	if !run("a.example", "10.1.1.1").Cached || run("a.example", "10.1.1.2").Cached {
		t.Fatal("cache not isolated by filter policy")
	}
	if got := run("block.example", "10.1.1.1"); got.Blocked || got.Upstream != good {
		t.Fatalf("exempt client lost route: %+v", got)
	}
	if got := run("block.example", "10.1.1.2"); !got.Filtered || !got.Blocked || got.Cached || got.Upstream != "" {
		t.Fatalf("cached response bypassed filter: %+v", got)
	}
	if trap.calls.Load() != 0 || successes.Load() != 3 || failures.Load() != 4 {
		t.Fatalf("calls default=%d good=%d bad=%d", trap.calls.Load(), successes.Load(), failures.Load())
	}
}

func TestCacheTTLAndOptions(t *testing.T) {
	q := new(dns.Msg).SetQuestion("example.org.", dns.TypeA)
	now := time.Now()
	key, ok := makeKey(q, "route", true)
	if !ok {
		t.Fatal("simple question not cacheable")
	}
	m := reply(q, dns.RcodeSuccess)
	m.Answer = []dns.RR{&dns.A{
		Hdr: dns.RR_Header{Name: q.Question[0].Name, Class: dns.ClassINET, Rrtype: dns.TypeA, Ttl: 9},
		A:   net.IPv4(192, 0, 2, 10),
	}}
	c := &cache{}
	c.put(key, m, "resolver", now)
	q.Id++
	got, _ := c.get(key, q, now.Add(5*time.Second))
	if got == nil || got.Id != q.Id || got.Answer[0].Header().Ttl != 4 || m.Answer[0].Header().Ttl != 9 {
		t.Fatal("incorrect TTL or ID")
	}
	if expired, _ := c.get(key, q, now.Add(9*time.Second)); expired != nil {
		t.Fatal("stale answer")
	}
	q.SetEdns0(1232, true)
	if k, ok := makeKey(q, "route", true); !ok || k == key || !k.do {
		t.Fatal("DNSSEC variant shared a cache entry")
	}
	opt := q.IsEdns0()
	opt.Option = append(opt.Option, &dns.EDNS0_SUBNET{
		Code: dns.EDNS0SUBNET, Family: 1, SourceNetmask: 24,
		Address: net.IP(netip.MustParseAddr("192.0.2.0").AsSlice()),
	})
	if _, ok := makeKey(q, "route", true); ok {
		t.Fatal("ECS question was cacheable")
	}
}
