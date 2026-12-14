package main

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"net/netip"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/AdguardTeam/urlfilter"
)

type source struct {
	ID      string `json:"id"`
	Name    string `json:"name"`
	URL     string `json:"url"`
	Enabled bool   `json:"enabled"`
	Count   int    `json:"count"`
	Updated string `json:"updated"`
	Error   string `json:"error"`
	Digest  string `json:"digest,omitempty"`
	body    string
}

type config struct {
	Enabled    bool     `json:"enabled"`
	AutoUpdate bool     `json:"autoUpdate"`
	UpdateTime string   `json:"updateTime"`
	Lists      []source `json:"lists"`
	Rules      []rule   `json:"rules"`
}

// Published snapshots and list bodies are immutable. Rebuilding the DNS
// index and syncing data to disk never take the query path's lock.
type snapshot struct {
	cfg    config
	engine *urlfilter.DNSEngine
	router *router
	cache  *cache
}

type queryStats struct {
	queries atomic.Uint64
	blocked atomic.Uint64
}

type service struct {
	dir, bootstrap string
	fetch          func(context.Context, string, int64) (string, error)
	mutate         sync.Mutex
	refreshing     sync.Mutex
	backupMu       sync.Mutex
	restored       atomic.Uint64
	mu             sync.RWMutex
	active         *snapshot
	exemptMu       sync.Mutex
	exempt         atomic.Pointer[map[netip.Addr]bool]
	stats          atomic.Pointer[queryStats]
	slots          chan struct{}
}

var (
	safeID = regexp.MustCompile(`^[a-zA-Z0-9_-]{1,64}$`)
	hashID = regexp.MustCompile(`^[0-9a-f]{64}$`)
)

func newID() string {
	b := make([]byte, 12)
	_, _ = rand.Read(b)
	return hex.EncodeToString(b)
}

func digest(data string) string {
	sum := sha256.Sum256([]byte(data))
	return hex.EncodeToString(sum[:])
}

func validTime(t string) bool {
	_, err := time.Parse("15:04", t)
	return len(t) == 5 && err == nil
}

// Write and sync the payload before replacing the sole reference to it.
// After a successful rename the new file is authoritative, even if a
// filesystem cannot fsync the directory.
func writeFile(dir, name, data string) error {
	f, err := os.CreateTemp(dir, ".dns-*")
	if err != nil {
		return err
	}
	defer os.Remove(f.Name())
	if _, err = f.WriteString(data); err == nil {
		err = f.Sync()
	}
	closeErr := f.Close()
	if err = errors.Join(err, closeErr); err != nil {
		return err
	}
	if err = os.Rename(f.Name(), filepath.Join(dir, name)); err != nil {
		return err
	}
	d, err := os.Open(dir)
	if err == nil {
		err = d.Sync()
		_ = d.Close()
	}
	if err != nil {
		log.Printf("не удалось синхронизировать каталог DNS: %v", err)
	}
	return nil
}

func saveJSON(dir, name string, value any) error {
	data, err := json.Marshal(value)
	if err != nil {
		return err
	}
	return writeFile(dir, name, string(data))
}

func parseExemptions(ips []string) (map[netip.Addr]bool, error) {
	out := make(map[netip.Addr]bool, len(ips))
	for _, raw := range ips {
		ip, err := netip.ParseAddr(raw)
		if err != nil || ip.Zone() != "" {
			return nil, errors.New("неверный IP в списке исключений DNS")
		}
		out[ip.Unmap()] = true
	}
	return out, nil
}

func (s *service) setExemptions(ips []string) error {
	next, err := parseExemptions(ips)
	if err != nil {
		return err
	}
	s.exemptMu.Lock()
	defer s.exemptMu.Unlock()
	if err := saveJSON(s.dir, "exemptions.json", ips); err != nil {
		return errors.New("не удалось сохранить исключения DNS")
	}
	s.exempt.Store(&next)
	return nil
}

func openService(dir, bootstrap string, initial config) (*service, error) {
	if err := os.MkdirAll(dir, 0700); err != nil {
		return nil, err
	}
	s := &service{
		dir: dir, bootstrap: bootstrap, fetch: download, slots: make(chan struct{}, 256),
	}
	var ips []string
	if data, err := os.ReadFile(filepath.Join(dir, "exemptions.json")); err == nil {
		if err := json.Unmarshal(data, &ips); err != nil {
			return nil, err
		}
	} else if !os.IsNotExist(err) {
		return nil, err
	}
	exempt, err := parseExemptions(ips)
	if err != nil {
		return nil, err
	}
	s.exempt.Store(&exempt)
	var cfg config
	data, err := os.ReadFile(filepath.Join(dir, "config.json"))
	create := os.IsNotExist(err)
	switch {
	case create:
		cfg = initial
	case err != nil:
		return nil, err
	default:
		if err := json.Unmarshal(data, &cfg); err != nil {
			return nil, err
		}
	}
	if !validTime(cfg.UpdateTime) || cfg.Lists == nil || cfg.Rules == nil {
		return nil, errors.New("повреждены настройки DNS")
	}
	for i := range cfg.Lists {
		l := &cfg.Lists[i]
		if l.Digest == "" && l.Count == 0 && l.URL != "" {
			continue
		}
		if !hashID.MatchString(l.Digest) {
			return nil, errors.New("некорректная ссылка на список DNS")
		}
		raw, err := os.ReadFile(filepath.Join(dir, l.Digest+".rules"))
		if err != nil {
			return nil, err
		}
		l.body = string(raw)
		if digest(l.body) != l.Digest || strings.Count(l.body, "\n") != l.Count {
			return nil, fmt.Errorf("повреждён список DNS %s", l.ID)
		}
	}
	engine, err := compileLists(cfg.Lists)
	if err != nil {
		return nil, err
	}
	r, err := newRouter(bootstrap, cfg.Rules)
	if err != nil {
		return nil, err
	}
	if create {
		if err := saveJSON(dir, "config.json", cfg); err != nil {
			r.close()
			return nil, err
		}
	}
	s.active = &snapshot{cfg, engine, r, &cache{}}
	s.resetStats()
	s.prune(cfg.Lists)
	return s, nil
}

func (s *service) current() *snapshot {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return s.active
}

func (s *service) resetStats() {
	s.stats.Store(new(queryStats))
}

func (s *service) clearCache() {
	// Serialize with change so a concurrent settings edit cannot restore
	// the old cache. In-flight lookups keep writing to their own snapshot.
	s.mutate.Lock()
	defer s.mutate.Unlock()
	s.mu.Lock()
	defer s.mu.Unlock()
	next := *s.active
	next.cache = &cache{}
	s.active = &next
}

// Caller holds mutate. Unreferenced blobs may remain after a crash between
// the two atomic renames. Only remove files from this store's namespace.
func (s *service) prune(lists []source) {
	keep := make(map[string]bool)
	for _, l := range lists {
		keep[l.Digest] = true
	}
	files, _ := os.ReadDir(s.dir)
	for _, f := range files {
		hash, ok := strings.CutSuffix(f.Name(), ".rules")
		if ok && hashID.MatchString(hash) && !keep[hash] && f.Type().IsRegular() {
			_ = os.Remove(filepath.Join(s.dir, f.Name()))
		}
	}
}

// A mutation owns its copy of Lists. Rules are immutable unless replaced
// wholesale. The final atomic config rename commits the complete generation.
func (s *service) change(edit func(*config) error, replaceRules bool) error {
	s.mutate.Lock()
	defer s.mutate.Unlock()
	old := s.current()
	next := *old
	next.cfg.Lists = slices.Clone(old.cfg.Lists)
	if err := edit(&next.cfg); err != nil {
		return err
	}
	if !validTime(next.cfg.UpdateTime) {
		return errors.New("укажите время в формате ЧЧ:ММ")
	}
	listsChanged := !slices.EqualFunc(old.cfg.Lists, next.cfg.Lists, func(a, b source) bool {
		return a.ID == b.ID && a.Digest == b.Digest && a.Enabled == b.Enabled
	})
	var err error
	if listsChanged {
		next.engine, err = compileLists(next.cfg.Lists)
		if err != nil {
			return err
		}
		for _, l := range next.cfg.Lists {
			if l.Digest == "" {
				continue
			}
			if _, err := os.Stat(filepath.Join(s.dir, l.Digest+".rules")); os.IsNotExist(err) {
				if err := writeFile(s.dir, l.Digest+".rules", l.body); err != nil {
					s.prune(old.cfg.Lists)
					return errors.New("не удалось сохранить список DNS")
				}
			} else if err != nil {
				return errors.New("не удалось проверить сохранённый список DNS")
			}
		}
	}
	if replaceRules {
		next.router, err = newRouter(s.bootstrap, next.cfg.Rules)
		if err != nil {
			return err
		}
	}
	if listsChanged || replaceRules || next.cfg.Enabled != old.cfg.Enabled {
		next.cache = &cache{}
	}
	if err := saveJSON(s.dir, "config.json", next.cfg); err != nil {
		if replaceRules {
			next.router.close()
		}
		s.prune(old.cfg.Lists)
		return errors.New("не удалось сохранить настройки DNS")
	}
	s.mu.Lock()
	s.active = &next
	s.mu.Unlock()
	if replaceRules {
		go old.router.close()
	}
	if listsChanged {
		s.prune(next.cfg.Lists)
	}
	return nil
}
