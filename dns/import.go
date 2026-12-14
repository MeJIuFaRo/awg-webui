package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"slices"
	"strings"
	"unicode/utf8"
)

const maxRouteSourceBytes = 1 << 20

// Both imports and full replacements accept JSON arrays. Stop at the route
// limit before allocating a slice for a potentially huge number of objects.
func readRouteArray(r io.Reader) ([]rule, error) {
	invalid := errors.New("некорректный JSON-массив маршрутов DNS")
	dec := json.NewDecoder(r)
	if tok, err := dec.Token(); err != nil || tok != json.Delim('[') {
		return nil, invalid
	}
	routes := []rule{}
	for dec.More() {
		if len(routes) >= maxRoutes {
			return nil, fmt.Errorf("допустимо до %d правил DNS", maxRoutes)
		}
		var entry rule
		if err := dec.Decode(&entry); err != nil {
			return nil, fmt.Errorf("некорректное правило %d в JSON-массиве", len(routes)+1)
		}
		routes = append(routes, entry)
	}
	if tok, err := dec.Token(); err != nil || tok != json.Delim(']') {
		return nil, invalid
	}
	if _, err := dec.Token(); err != io.EOF {
		return nil, invalid
	}
	return routes, nil
}

func parseRoutes(text string) ([]rule, error) {
	if len(text) > maxRouteSourceBytes || !utf8.ValidString(text) || strings.ContainsRune(text, 0) {
		return nil, errors.New("нужен файл маршрутов UTF-8 размером до 1 МиБ")
	}
	text = strings.TrimPrefix(text, "\ufeff")
	var routes []rule
	if strings.HasPrefix(strings.TrimSpace(text), "[") {
		var err error
		routes, err = readRouteArray(strings.NewReader(text))
		if err != nil {
			return nil, err
		}
	} else {
		line := 0
		for raw := range strings.SplitSeq(text, "\n") {
			line++
			data, _, _ := strings.Cut(raw, "#")
			var fields []string
			for field := range strings.FieldsSeq(data) {
				if len(fields) == 7 {
					return nil, fmt.Errorf("строка %d: допустимо до 6 DNS-серверов", line)
				}
				// Don't retain the entire input via a short domain or address.
				fields = append(fields, strings.Clone(field))
			}
			if len(fields) == 0 {
				continue
			}
			if len(fields) < 2 {
				return nil, fmt.Errorf("строка %d: укажите домен и от 1 до 6 DNS-серверов", line)
			}
			if len(routes) >= maxRoutes {
				return nil, fmt.Errorf("допустимо до %d правил DNS", maxRoutes)
			}
			routes = append(routes, rule{Domain: fields[0], Upstreams: fields[1:], Enabled: true})
		}
	}
	if len(routes) == 0 {
		return nil, errors.New("источник не содержит маршрутов DNS")
	}
	return routes, nil
}

func (s *service) importRules(ctx context.Context, req json.RawMessage) error {
	generation := s.restored.Load()
	// Read one key explicitly. Decoding to a map would discard duplicate keys.
	dec := json.NewDecoder(bytes.NewReader(req))
	first, err := dec.Token()
	if err != nil || first != json.Delim('{') || !utf8.Valid(req) {
		return errors.New("ожидается объект JSON в кодировке UTF-8")
	}
	key, err := dec.Token()
	var text string
	if err != nil || (key != "text" && key != "url") || dec.Decode(&text) != nil || dec.More() {
		return errors.New("укажите ровно один источник маршрутов: url или text")
	}
	if key == "url" {
		raw := strings.TrimSpace(text)
		if err := validURL(raw); err != nil {
			return err
		}
		text, err = s.fetch(ctx, raw, maxRouteSourceBytes)
		if err != nil {
			return err
		}
	}
	incoming, err := parseRoutes(text)
	if err != nil {
		return err
	}
	// Only merge after fetching. Edits made during the download take precedence.
	return s.change(func(cfg *config) error {
		if ctx.Err() != nil || generation != s.restored.Load() {
			return errors.New("импорт маршрутов DNS прерван")
		}
		if len(cfg.Rules)+len(incoming) > maxRoutes {
			return fmt.Errorf("после импорта должно быть не более %d правил DNS", maxRoutes)
		}
		seen := make(map[string]bool)
		merged := make([]rule, 0, len(cfg.Rules)+len(incoming))
		for _, existing := range cfg.Rules {
			seen[existing.Domain] = true
			// newRouter normalizes upstreams in place. Keep live snapshots immutable.
			existing.Upstreams = slices.Clone(existing.Upstreams)
			merged = append(merged, existing)
		}
		for i, entry := range incoming {
			domain := canonical(entry.Domain)
			if !validName(strings.TrimPrefix(domain, "*.")) {
				return fmt.Errorf("импортируемое правило %d: некорректное доменное имя", i+1)
			}
			if seen[domain] {
				return fmt.Errorf("маршрут для %s уже существует или повторяется в источнике", domain)
			}
			seen[domain] = true
			entry.ID = "" // IDs are local to this installation.
			merged = append(merged, entry)
		}
		cfg.Rules = merged
		return nil
	}, true)
}
