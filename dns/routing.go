package main

import (
	"context"
	"errors"
	"fmt"
	"net"
	"net/netip"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/IrineSistiana/mosdns/v5/pkg/pool"
	"github.com/IrineSistiana/mosdns/v5/pkg/upstream"
	"github.com/miekg/dns"
)

const maxRoutes = 256

type rule struct {
	ID         string   `json:"id"`
	Domain     string   `json:"domain"`
	Subdomains bool     `json:"subdomains"`
	Upstreams  []string `json:"upstreams"`
	Enabled    bool     `json:"enabled"`
}

func (r rule) matches(host string) bool {
	suffix, wild := strings.CutPrefix(r.Domain, "*.")
	return r.Enabled && ((!wild && host == suffix) ||
		((wild || r.Subdomains) && strings.HasSuffix(host, "."+suffix)))
}

func canonical(s string) string {
	return strings.ToLower(strings.TrimSuffix(strings.TrimSpace(s), "."))
}

// The UI and text lists accept ASCII and IDNA A-labels. Permit underscore
// labels for queries such as _acme-challenge and SRV lookups.
func validName(s string) bool {
	if len(s) == 0 || len(s) > 253 {
		return false
	}
	for part := range strings.SplitSeq(s, ".") {
		if len(part) == 0 || len(part) > 63 || part[0] == '-' || part[len(part)-1] == '-' {
			return false
		}
		for _, c := range part {
			if !(c >= 'a' && c <= 'z' || c >= '0' && c <= '9' || c == '-' || c == '_') {
				return false
			}
		}
	}
	return true
}

func newUpstream(addr, bootstrap string) (upstream.Upstream, error) {
	invalid := errors.New("недопустимый адрес DNS-сервера")
	if len(addr) > 1024 || strings.ContainsAny(addr, "# \t\r\n") {
		return nil, invalid
	}
	u, err := url.Parse(addr)
	if err != nil || u.Hostname() == "" || u.User != nil || strings.HasSuffix(u.Host, ":") ||
		u.Opaque != "" {
		return nil, invalid
	}
	if port := u.Port(); port != "" {
		p, err := strconv.ParseUint(port, 10, 16)
		if err != nil || p == 0 || p == 1053 {
			return nil, invalid
		}
	}
	params, err := url.ParseQuery(u.RawQuery)
	if err != nil || len(params) > 1 || (len(params) == 1 && len(params["bootstrap"]) != 1) {
		return nil, invalid
	}
	if len(params) == 1 {
		bootstrap = params.Get("bootstrap")
	}
	bs, err := netip.ParseAddr(bootstrap)
	if err != nil || bs.Zone() != "" || !bs.IsGlobalUnicast() {
		return nil, errors.New("для bootstrap необходим IP-адрес DNS-сервера")
	}
	u.RawQuery, u.ForceQuery = "", false
	ip, ipErr := netip.ParseAddr(u.Hostname())
	if ipErr == nil {
		if ip.Zone() != "" || ip.IsUnspecified() || ip.IsMulticast() {
			return nil, invalid
		}
	} else if !validName(canonical(u.Hostname())) {
		return nil, invalid
	}
	switch u.Scheme {
	case "udp", "tcp":
		if ipErr != nil {
			return nil, errors.New("для TCP и UDP укажите IP-адрес")
		}
	case "https":
		if u.Path == "" {
			u.Path = "/dns-query"
		}
	case "quic", "tls":
	default:
		return nil, errors.New("поддерживаются udp://, tcp://, tls://, https:// и quic://")
	}
	if u.Scheme != "https" && u.Path != "" {
		return nil, invalid
	}
	if ip.Is6() && u.Port() == "" {
		ports := map[string]string{"udp": "53", "tcp": "53", "tls": "853", "quic": "853", "https": "443"}
		u.Host = net.JoinHostPort(ip.String(), ports[u.Scheme])
	}
	client, err := upstream.NewUpstream(u.String(), upstream.Opt{Bootstrap: bs.String()})
	if err != nil {
		return nil, invalid
	}
	return client, nil
}

type router struct {
	fallback string
	servers  map[string]upstream.Upstream
	users    sync.WaitGroup
}

func (r *router) close() {
	r.users.Wait()
	for _, server := range r.servers {
		_ = server.Close()
	}
}

func newRouter(bootstrap string, rules []rule) (*router, error) {
	if len(rules) > maxRoutes {
		return nil, fmt.Errorf("допустимо до %d правил DNS", maxRoutes)
	}
	r := &router{
		fallback: "tcp://" + net.JoinHostPort(bootstrap, "53"),
		servers:  make(map[string]upstream.Upstream),
	}
	complete := false
	defer func() {
		if !complete {
			r.close()
		}
	}()
	client, err := newUpstream(r.fallback, bootstrap)
	if err != nil {
		return nil, fmt.Errorf("AWG_DNS: %w", err)
	}
	r.servers[r.fallback] = client
	ids := make(map[string]bool)
	for i := range rules {
		entry := &rules[i]
		entry.Domain = canonical(entry.Domain)
		if !validName(strings.TrimPrefix(entry.Domain, "*.")) {
			return nil, fmt.Errorf("правило %d: некорректное доменное имя", i+1)
		}
		if entry.ID == "" {
			entry.ID = newID()
		}
		if !safeID.MatchString(entry.ID) || ids[entry.ID] {
			return nil, fmt.Errorf("правило %d: некорректный или повторяющийся ID", i+1)
		}
		ids[entry.ID] = true
		if len(entry.Upstreams) < 1 || len(entry.Upstreams) > 6 {
			return nil, fmt.Errorf("правило %d: укажите от 1 до 6 DNS-серверов", i+1)
		}
		for j, raw := range entry.Upstreams {
			addr := strings.TrimSpace(raw)
			if ip, e := netip.ParseAddr(addr); e == nil {
				addr = "udp://" + net.JoinHostPort(ip.String(), "53")
			} else if endpoint, e := netip.ParseAddrPort(addr); e == nil {
				addr = "udp://" + endpoint.String()
			}
			entry.Upstreams[j] = addr
			if _, ok := r.servers[addr]; ok {
				continue
			}
			if len(r.servers) >= 65 {
				return nil, errors.New("допустимо до 64 разных DNS-серверов")
			}
			server, err := newUpstream(addr, bootstrap)
			if err != nil {
				return nil, fmt.Errorf("правило %d: %w", i+1, err)
			}
			r.servers[addr] = server
		}
	}
	complete = true
	return r, nil
}

// Keep the original question and ID even when a transport uses its own ID
// (multiplexed connections or DoQ). Discard mismatched or truncated replies.
func exchange(ctx context.Context, server upstream.Upstream, packet []byte, q *dns.Msg) *dns.Msg {
	ctx, cancel := context.WithTimeout(ctx, 2500*time.Millisecond)
	defer cancel()
	buf, err := server.ExchangeContext(ctx, packet)
	if err != nil || buf == nil {
		return nil
	}
	defer pool.ReleaseBuf(buf)
	msg := new(dns.Msg)
	if msg.Unpack(*buf) != nil || !msg.Response || msg.Truncated || msg.Opcode != q.Opcode ||
		len(msg.Question) != 1 || (msg.Rcode != dns.RcodeSuccess && msg.Rcode != dns.RcodeNameError) {
		return nil
	}
	got, want := msg.Question[0], q.Question[0]
	if got.Qtype != want.Qtype || got.Qclass != want.Qclass || !strings.EqualFold(got.Name, want.Name) {
		return nil
	}
	msg.Id, msg.Question[0] = q.Id, want
	return msg
}
