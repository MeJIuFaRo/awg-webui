package main

import (
	"encoding/json"
	"fmt"
	"net"
	"strings"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/miekg/dns"
)

func TestDNSActions(t *testing.T) {
	var calls atomic.Int32
	resolver := testUpstream(t, "tcp", dns.RcodeSuccess, &calls)
	s := testService(t, t.TempDir())
	h := s.control()
	request(t, h, "PUT", apiRoot+"/rules", fmt.Sprintf(`{"rules":[{"domain":"ok.test","upstreams":[%q]}]}`, resolver), 200)
	request(t, h, "POST", apiRoot+"/lists", `{"name":"Ads","text":"block.test"}`, 200)
	initial := request(t, h, "PATCH", apiRoot, `{"enabled":true,"autoUpdate":true}`, 200)
	address := strings.TrimPrefix(testDNSServer(t, "udp", s), "udp://")
	query := func(name string, code int) {
		t.Helper()
		msg, _, err := new(dns.Client).Exchange(new(dns.Msg).SetQuestion(name, dns.TypeA), address)
		if err != nil || msg.Rcode != code {
			t.Fatalf("query %s: %v, %v", name, msg, err)
		}
	}
	query("block.test.", dns.RcodeNameError)
	query("ok.test.", dns.RcodeSuccess)
	for _, path := range []string{"/cache/clear", "/stats/reset"} {
		request(t, h, "GET", apiRoot+path, "", 404)
		for _, invalid := range []string{"", "null", "[]", `{"enabled":false}`, "{} {}"} {
			request(t, h, "POST", apiRoot+path, invalid, 400)
		}
	}
	updated := request(t, h, "PATCH", apiRoot, `{"updateTime":"23:59"}`, 200)
	var status struct {
		UpdateTime       string
		Queries, Blocked uint64
	}
	if err := json.Unmarshal([]byte(updated), &status); err != nil ||
		status.UpdateTime != "23:59" || status.Queries != 2 || status.Blocked != 1 {
		t.Fatalf("incorrect status after changing only updateTime: %s (%v)", updated, err)
	}
	zero := request(t, h, "POST", apiRoot+"/stats/reset", "{}", 200)
	if zero != strings.Replace(initial, "04:30", "23:59", 1) || zero != request(t, h, "GET", apiRoot, "", 200) {
		t.Fatalf("reset did not preserve settings or zero both counters: %s", zero)
	}
	query("ok.test.", dns.RcodeSuccess)
	if calls.Load() != 1 {
		t.Fatal("reset or schedule change evicted a live cache entry")
	}
	query("block.test.", dns.RcodeNameError)
	cleared := request(t, h, "POST", apiRoot+"/cache/clear", "{}", 200)
	if cleared != updated || cleared != request(t, h, "GET", apiRoot, "", 200) {
		t.Fatalf("clear changed counters or settings: %s", cleared)
	}
	query("ok.test.", dns.RcodeSuccess)
	query("ok.test.", dns.RcodeSuccess)
	if calls.Load() != 2 {
		t.Fatalf("expected one fresh lookup after clear, got %d total calls", calls.Load())
	}
}

func TestDNSActionsDuringQuery(t *testing.T) {
	for _, blocked := range []bool{false, true} {
		t.Run(fmt.Sprintf("blocked=%t", blocked), func(t *testing.T) {
			started, release := make(chan struct{}), make(chan struct{})
			unblock := sync.OnceFunc(func() { close(release) })
			defer unblock()
			var calls atomic.Int32
			resolver := testDNSServer(t, "tcp", dns.HandlerFunc(func(w dns.ResponseWriter, m *dns.Msg) {
				if calls.Add(1) == 1 {
					close(started)
					<-release
				}
				r := reply(m, dns.RcodeSuccess)
				name := m.Question[0].Name
				if blocked {
					r.Answer = append(r.Answer, &dns.CNAME{
						Hdr:    dns.RR_Header{Name: name, Rrtype: dns.TypeCNAME, Class: dns.ClassINET, Ttl: 60},
						Target: "block.test.",
					})
					name = "block.test."
				}
				r.Answer = append(r.Answer, &dns.A{
					Hdr: dns.RR_Header{Name: name, Rrtype: dns.TypeA, Class: dns.ClassINET, Ttl: 60},
					A:   net.IPv4(192, 0, 2, 1),
				})
				_ = w.WriteMsg(r)
			}))
			s := testService(t, t.TempDir())
			h := s.control()
			request(t, h, "PUT", apiRoot+"/rules", fmt.Sprintf(`{"rules":[{"domain":"other.test","upstreams":[%q]}]}`, resolver), 200)
			s.current().router.fallback = resolver
			request(t, h, "POST", apiRoot+"/lists", `{"name":"Ads","text":"block.test"}`, 200)
			initial := request(t, h, "PATCH", apiRoot, `{"enabled":true}`, 200)
			address := strings.TrimPrefix(testDNSServer(t, "udp", s), "udp://")
			want := dns.RcodeSuccess
			if blocked {
				want = dns.RcodeNameError
			}
			done := make(chan error, 1)
			go func() {
				msg, _, err := new(dns.Client).Exchange(new(dns.Msg).SetQuestion("slow.test.", dns.TypeA), address)
				if err == nil && msg.Rcode != want {
					err = fmt.Errorf("unexpected response: %v", msg)
				}
				done <- err
			}()
			select {
			case <-started:
			case err := <-done:
				t.Fatalf("query ended before reaching upstream: %v", err)
			}
			request(t, h, "POST", apiRoot+"/stats/reset", "{}", 200)
			request(t, h, "POST", apiRoot+"/cache/clear", "{}", 200)
			unblock()
			if err := <-done; err != nil {
				t.Fatal(err)
			}
			if got := request(t, h, "GET", apiRoot, "", 200); got != initial {
				t.Fatalf("late query changed reset statistics: %s", got)
			}
			out, err := s.check(t.Context(), checkRequest{IP: "127.0.0.1", Domain: "slow.test", Type: "A"})
			if err != nil || out.Cached || out.Rcode != dns.RcodeToString[want] || out.Blocked != blocked || calls.Load() != 2 {
				t.Fatalf("late response affected new cache: %+v, %v", out, err)
			}
		})
	}
}
