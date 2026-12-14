package main

import (
	"sync"
	"time"

	"github.com/miekg/dns"
)

// Only cache ordinary positive responses. Never share ECS, cookies, TSIG,
// answer variants with different query flags, routes or filtering policies.
type cacheKey struct {
	name, route string
	kind        uint16
	rd, cd, ad  bool
	edns, do    bool
	filtered    bool
}

type cacheEntry struct {
	message  *dns.Msg
	upstream string
	saved    time.Time
	maxAge   uint32
}

type cache struct {
	mu      sync.Mutex
	entries map[cacheKey]cacheEntry
}

func makeKey(q *dns.Msg, route string, filtered bool) (cacheKey, bool) {
	key := cacheKey{
		name: canonical(q.Question[0].Name), route: route, kind: q.Question[0].Qtype,
		rd: q.RecursionDesired, cd: q.CheckingDisabled, ad: q.AuthenticatedData, filtered: filtered,
	}
	if len(q.Extra) > 0 {
		opt := q.IsEdns0()
		if len(q.Extra) != 1 || opt == nil || opt.Version() != 0 || len(opt.Option) > 0 || opt.Z() != 0 {
			return key, false
		}
		key.edns, key.do = true, opt.Do()
	}
	return key, true
}

func (c *cache) get(key cacheKey, q *dns.Msg, now time.Time) (*dns.Msg, string) {
	c.mu.Lock()
	entry, found := c.entries[key]
	age := uint32(now.Sub(entry.saved) / time.Second)
	if found && age >= entry.maxAge {
		delete(c.entries, key)
		found = false
	}
	c.mu.Unlock()
	if !found {
		return nil, ""
	}
	m := entry.message.Copy()
	m.Id, m.Question[0] = q.Id, q.Question[0]
	for _, section := range [][]dns.RR{m.Answer, m.Ns, m.Extra} {
		for _, rr := range section {
			if rr.Header().Rrtype != dns.TypeOPT {
				rr.Header().Ttl -= age
			}
		}
	}
	return m, entry.upstream
}

func (c *cache) put(key cacheKey, msg *dns.Msg, upstream string, now time.Time) {
	if msg.Rcode != dns.RcodeSuccess || msg.Truncated || len(msg.Answer) == 0 || msg.Len() > 4096 {
		return
	}
	age := uint32(3600)
	for _, section := range [][]dns.RR{msg.Answer, msg.Ns, msg.Extra} {
		for _, rr := range section {
			if opt, ok := rr.(*dns.OPT); ok {
				if len(opt.Option) != 0 || opt.Version() != 0 {
					return
				}
				continue
			}
			if rr.Header().Rrtype == dns.TypeTSIG || rr.Header().Ttl == 0 {
				return
			}
			age = min(age, rr.Header().Ttl)
		}
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.entries == nil {
		c.entries = make(map[cacheKey]cacheEntry)
	}
	if len(c.entries) >= 2048 {
		for k := range c.entries {
			delete(c.entries, k)
			break
		}
	}
	c.entries[key] = cacheEntry{msg.Copy(), upstream, now, age}
}
