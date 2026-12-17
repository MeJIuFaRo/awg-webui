package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"slices"
	"strings"
	"sync"
	"time"
)

const apiRoot = "/api/v1/dns"

func respond(w http.ResponseWriter, status int, value any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(value)
}

func reject(w http.ResponseWriter, err error) {
	status := http.StatusBadRequest
	if errors.Is(err, errListMissing) {
		status = http.StatusNotFound
	}
	if errors.Is(err, errListChanged) {
		status = http.StatusConflict
	}
	respond(w, status, map[string]string{"error": err.Error()})
}

func decode(w http.ResponseWriter, r *http.Request, dst any) error {
	limit := int64(1 << 20)
	if strings.HasPrefix(r.URL.Path, apiRoot+"/lists") {
		limit = 40 << 20
	} else if r.URL.Path == apiRoot+"/rules/import" || r.URL.Path == apiRoot+"/rules" {
		limit = 2 << 20
	}
	dec := json.NewDecoder(http.MaxBytesReader(w, r.Body, limit))
	dec.DisallowUnknownFields()
	if err := dec.Decode(dst); err != nil {
		if errors.Is(err, io.EOF) && r.URL.Path == apiRoot+"/refresh" {
			return nil
		}
		return errors.New("неверный или слишком большой JSON-запрос")
	}
	if dec.Decode(new(any)) != io.EOF {
		return errors.New("лишние данные после JSON-запроса")
	}
	return nil
}

func (s *service) status(w http.ResponseWriter) {
	cfg := s.current().cfg
	cfg.Lists = slices.Clone(cfg.Lists)
	for i := range cfg.Lists {
		cfg.Lists[i].Digest = ""
	}
	stats := s.stats.Load()
	// Each block follows a query. Read in reverse order to keep blocked
	// at or below queries even while new requests are arriving.
	blocked := stats.blocked.Load()
	respond(w, http.StatusOK, struct {
		config
		Queries uint64 `json:"queries"`
		Blocked uint64 `json:"blocked"`
	}{cfg, stats.queries.Load(), blocked})
}

// Preserve the enabled-by-default behavior for rules created by API users.
func (rule *rule) UnmarshalJSON(data []byte) error {
	type plain struct {
		ID         string   `json:"id"`
		Domain     string   `json:"domain"`
		Subdomains bool     `json:"subdomains"`
		Upstreams  []string `json:"upstreams"`
		Enabled    *bool    `json:"enabled"`
	}
	var p plain
	dec := json.NewDecoder(strings.NewReader(string(data)))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&p); err != nil {
		return err
	}
	rule.ID, rule.Domain, rule.Subdomains, rule.Upstreams = p.ID, p.Domain, p.Subdomains, p.Upstreams
	rule.Enabled = p.Enabled == nil || *p.Enabled
	return nil
}

func (s *service) control() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /backup", s.exportBackup)
	mux.HandleFunc("POST /backup/validate", s.receiveBackup)
	mux.HandleFunc("POST /backup/restore", s.receiveBackup)
	mux.HandleFunc("GET /health", func(w http.ResponseWriter, _ *http.Request) {
		respond(w, http.StatusOK, map[string]bool{"ok": true})
	})
	// Local diagnostic counters only. Do not copy lists, names or client IPs
	// into the logging process.
	mux.HandleFunc("GET /counters", func(w http.ResponseWriter, _ *http.Request) {
		stats := s.stats.Load()
		blocked := stats.blocked.Load()
		respond(w, http.StatusOK, map[string]uint64{"queries": stats.queries.Load(), "blocked": blocked})
	})
	mux.HandleFunc("GET "+apiRoot, func(w http.ResponseWriter, _ *http.Request) {
		s.status(w)
	})
	mutate := func(pattern string, fn func(http.ResponseWriter, *http.Request) error) {
		mux.HandleFunc(pattern, func(w http.ResponseWriter, r *http.Request) {
			if err := fn(w, r); err != nil {
				reject(w, err)
				return
			}
			s.status(w)
		})
	}
	action := func(path string, run func()) {
		mutate("POST "+apiRoot+path, func(w http.ResponseWriter, r *http.Request) error {
			var req *struct{}
			if err := decode(w, r, &req); err != nil {
				return err
			}
			if req == nil {
				return errors.New("ожидается пустой объект JSON")
			}
			run()
			return nil
		})
	}
	action("/cache/clear", s.clearCache)
	action("/stats/reset", s.resetStats)
	mutate("PATCH "+apiRoot, func(w http.ResponseWriter, r *http.Request) error {
		var req struct {
			Enabled    *bool   `json:"enabled"`
			AutoUpdate *bool   `json:"autoUpdate"`
			UpdateTime *string `json:"updateTime"`
		}
		if err := decode(w, r, &req); err != nil {
			return err
		}
		return s.change(func(cfg *config) error {
			if req.Enabled != nil {
				cfg.Enabled = *req.Enabled
			}
			if req.AutoUpdate != nil {
				cfg.AutoUpdate = *req.AutoUpdate
			}
			if req.UpdateTime != nil {
				cfg.UpdateTime = *req.UpdateTime
			}
			return nil
		}, false)
	})
	var upload sync.Mutex
	editList := func(w http.ResponseWriter, r *http.Request) error {
		if !upload.TryLock() {
			return errors.New("дождитесь окончания загрузки списка DNS")
		}
		defer upload.Unlock()
		var req listPatch
		if err := decode(w, r, &req); err != nil {
			return err
		}
		return s.setList(r.Context(), r.PathValue("id"), req)
	}
	mutate("POST "+apiRoot+"/lists", editList)
	mutate("PATCH "+apiRoot+"/lists/{id}", editList)
	mutate("DELETE "+apiRoot+"/lists/{id}", func(w http.ResponseWriter, r *http.Request) error {
		return s.change(func(cfg *config) error {
			i := findList(cfg.Lists, r.PathValue("id"))
			if i < 0 {
				return errListMissing
			}
			cfg.Lists = slices.Delete(cfg.Lists, i, i+1)
			return nil
		}, false)
	})
	mutate("POST "+apiRoot+"/refresh", func(w http.ResponseWriter, r *http.Request) error {
		var req struct {
			ID string `json:"id"`
		}
		if err := decode(w, r, &req); err != nil {
			return err
		}
		ctx, cancel := context.WithTimeout(r.Context(), 50*time.Second)
		defer cancel()
		return s.refresh(ctx, req.ID, false)
	})
	mutate("PUT "+apiRoot+"/order", func(w http.ResponseWriter, r *http.Request) error {
		var req struct {
			IDs []string `json:"ids"`
		}
		if err := decode(w, r, &req); err != nil {
			return err
		}
		return s.order(req.IDs)
	})
	mutate("POST "+apiRoot+"/rules/import", func(w http.ResponseWriter, r *http.Request) error {
		var req json.RawMessage
		if err := decode(w, r, &req); err != nil {
			return err
		}
		return s.importRules(r.Context(), req)
	})
	mutate("PUT "+apiRoot+"/rules", func(w http.ResponseWriter, r *http.Request) error {
		var req struct {
			Rules json.RawMessage `json:"rules"`
		}
		if err := decode(w, r, &req); err != nil {
			return err
		}
		if req.Rules == nil {
			return errors.New("поле rules должно быть массивом правил")
		}
		rules, err := readRouteArray(bytes.NewReader(req.Rules))
		if err != nil {
			return err
		}
		return s.change(func(cfg *config) error {
			cfg.Rules = rules
			return nil
		}, true)
	})
	mux.HandleFunc("POST "+apiRoot+"/check", func(w http.ResponseWriter, r *http.Request) {
		var req checkRequest
		if err := decode(w, r, &req); err != nil {
			reject(w, err)
			return
		}
		out, err := s.check(r.Context(), req)
		if err != nil {
			reject(w, err)
			return
		}
		respond(w, http.StatusOK, out)
	})
	mux.HandleFunc("PUT /exemptions", func(w http.ResponseWriter, r *http.Request) {
		var req struct {
			IPs []string `json:"ips"`
		}
		if err := decode(w, r, &req); err != nil {
			reject(w, err)
			return
		}
		if req.IPs == nil {
			reject(w, errors.New("поле ips должно быть массивом адресов"))
			return
		}
		if err := s.setExemptions(req.IPs); err != nil {
			reject(w, err)
			return
		}
		respond(w, http.StatusOK, map[string]bool{"ok": true})
	})
	mux.HandleFunc("/", func(w http.ResponseWriter, _ *http.Request) {
		respond(w, http.StatusNotFound, map[string]string{"error": "метод DNS API не найден"})
	})
	return mux
}
