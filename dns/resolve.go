package main

import (
	"context"
	"errors"
	"net"
	"net/netip"
	"strings"
	"time"

	"github.com/miekg/dns"
)

type result struct {
	// Filtered reports a block on the queried name. Blocked also includes
	// indirect blocks on a CNAME returned by the default resolver.
	Filtered     bool     `json:"filtered"`
	Blocked      bool     `json:"blocked"`
	BlockedCNAME string   `json:"blockedCname,omitempty"`
	List         string   `json:"list"`
	Rule         string   `json:"rule"`
	Upstream     string   `json:"upstream"`
	Answers      []string `json:"answers"`
	Cached       bool     `json:"cached"`
	MS           int64    `json:"ms"`
	Rcode        string   `json:"rcode"`
}

func reply(q *dns.Msg, code int) *dns.Msg {
	m := new(dns.Msg).SetRcode(q, code)
	m.RecursionAvailable = true
	return m
}

func (s *service) resolve(ctx context.Context, q *dns.Msg, ip netip.Addr, out *result) *dns.Msg {
	if len(q.Question) != 1 || q.Response || q.Truncated || len(q.Answer) != 0 || len(q.Ns) != 0 ||
		len(q.Extra) > 1 || (len(q.Extra) == 1 && q.IsEdns0() == nil) {
		return reply(q, dns.RcodeFormatError)
	}
	question := q.Question[0]
	if q.Opcode != dns.OpcodeQuery || question.Qclass != dns.ClassINET ||
		question.Qtype == dns.TypeAXFR || question.Qtype == dns.TypeIXFR {
		return reply(q, dns.RcodeRefused)
	}
	select {
	case s.slots <- struct{}{}:
		defer func() { <-s.slots }()
	default:
		return reply(q, dns.RcodeServerFailure)
	}

	s.mu.RLock()
	state := s.active
	state.router.users.Add(1)
	s.mu.RUnlock()
	defer state.router.users.Done()

	host := canonical(question.Name)
	route := ""
	targets := []string{state.router.fallback}
	for _, entry := range state.cfg.Rules {
		if entry.matches(host) {
			route, out.Rule, targets = entry.ID, entry.Domain, entry.Upstreams
			break
		}
	}
	ip = ip.Unmap()
	// Preserve per-policy cache isolation even for clients whose requests
	// match the same route. A route takes precedence for the whole answer.
	filterEnabled := state.cfg.Enabled && !(*s.exempt.Load())[ip]
	checkAliases := false
	if route == "" && filterEnabled {
		block, list := state.match(host, question.Qtype, ip)
		if block {
			out.Filtered, out.Blocked, out.List = true, true, list
			return reply(q, dns.RcodeNameError)
		}
		// An explicit @@ exception also allows the answer's CNAME chain.
		// Never report the exception's source as a blocking list.
		checkAliases = list == ""
	}

	key, cacheable := makeKey(q, route, filterEnabled)
	var answer *dns.Msg
	if cacheable {
		answer, out.Upstream = state.cache.get(key, q, time.Now())
		out.Cached = answer != nil
	}
	if answer == nil {
		packet, err := q.Pack()
		if err != nil {
			return reply(q, dns.RcodeFormatError)
		}
		for _, addr := range targets {
			out.Upstream = addr
			answer = exchange(ctx, state.router.servers[addr], packet, q)
			if answer != nil {
				break
			}
			if ctx.Err() != nil {
				break
			}
		}
		if answer == nil {
			// A matched route is authoritative even when every server fails.
			return reply(q, dns.RcodeServerFailure)
		}
	}
	if checkAliases {
		for _, rr := range answer.Answer {
			if alias, ok := rr.(*dns.CNAME); ok {
				target := canonical(alias.Target)
				block, list := state.match(target, question.Qtype, ip)
				if block {
					out.Blocked, out.BlockedCNAME, out.List = true, target, list
					return reply(q, dns.RcodeNameError)
				}
			}
		}
	}
	if cacheable && !out.Cached {
		state.cache.put(key, answer, out.Upstream, time.Now())
	}
	return answer
}

func (s *service) ServeDNS(w dns.ResponseWriter, q *dns.Msg) {
	ip, err := netip.ParseAddrPort(w.RemoteAddr().String())
	if err != nil {
		_ = w.WriteMsg(reply(q, dns.RcodeRefused))
		return
	}
	// Keep both increments in the same generation even if statistics are
	// reset while waiting for an upstream CNAME.
	stats := s.stats.Load()
	stats.queries.Add(1)
	var out result
	m := s.resolve(context.Background(), q, ip.Addr(), &out)
	if out.Blocked {
		stats.blocked.Add(1)
	}
	if _, udp := w.RemoteAddr().(*net.UDPAddr); udp {
		size := dns.MinMsgSize
		if opt := q.IsEdns0(); opt != nil {
			size = max(size, min(int(opt.UDPSize()), 1232))
		}
		m.Truncate(size)
	}
	_ = w.WriteMsg(m)
}

type checkRequest struct {
	IP     string `json:"ip"`
	Domain string `json:"domain"`
	Type   string `json:"type"`
}

func (s *service) check(ctx context.Context, req checkRequest) (result, error) {
	out := result{Answers: []string{}}
	ip, err := netip.ParseAddr(req.IP)
	if err != nil || ip.Zone() != "" {
		return out, errors.New("укажите корректный IP клиента")
	}
	host := canonical(req.Domain)
	if !validName(host) {
		return out, errors.New("некорректное доменное имя")
	}
	kind, ok := dns.StringToType[strings.ToUpper(req.Type)]
	if !ok || kind == dns.TypeAXFR || kind == dns.TypeIXFR || kind == dns.TypeNone {
		return out, errors.New("неизвестный тип DNS-записи")
	}
	started := time.Now()
	q := new(dns.Msg).SetQuestion(dns.Fqdn(host), kind)
	m := s.resolve(ctx, q, ip, &out)
	out.MS = time.Since(started).Milliseconds()
	out.Rcode = dns.RcodeToString[m.Rcode]
	for _, rr := range m.Answer {
		out.Answers = append(out.Answers, rr.String())
	}
	return out, nil
}
