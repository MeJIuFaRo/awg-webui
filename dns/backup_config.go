package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"
)

// Check the shape before unmarshalling. A small archive can contain millions
// of empty items. Duplicate, null and omitted settings are ambiguous on restore.
func backupObject(d *json.Decoder, section string) bool {
	var required []string
	switch section {
	case "config":
		required = []string{"enabled", "autoUpdate", "updateTime", "lists", "rules"}
	case "lists":
		required = []string{"id", "name", "url", "enabled", "count", "updated", "error"}
	case "rules":
		required = []string{"id", "domain", "subdomains", "upstreams", "enabled"}
	}
	if tok, err := d.Token(); err != nil || tok != json.Delim('{') {
		return false
	}
	seen := make(map[string]bool)
	for d.More() {
		tok, err := d.Token()
		field, ok := tok.(string)
		if err != nil || !ok || seen[field] ||
			(!slices.Contains(required, field) && !(section == "lists" && field == "digest")) {
			return false
		}
		seen[field] = true
		value, err := d.Token()
		if err != nil || value == nil {
			return false
		}
		limit := 0
		switch field {
		case "lists":
			limit = 32
		case "rules":
			limit = maxRoutes
		case "upstreams":
			limit = 6
		default:
			if _, nested := value.(json.Delim); nested {
				return false
			}
			continue
		}
		if value != json.Delim('[') {
			return false
		}
		for i := 0; d.More(); i++ {
			if i >= limit {
				return false
			}
			if field == "upstreams" {
				addr, err := d.Token()
				if _, ok := addr.(string); err != nil || !ok {
					return false
				}
			} else if !backupObject(d, field) {
				return false
			}
		}
		if tok, err := d.Token(); err != nil || tok != json.Delim(']') {
			return false
		}
	}
	for _, field := range required {
		if !seen[field] {
			return false
		}
	}
	tok, err := d.Token()
	return err == nil && tok == json.Delim('}')
}

func decodeBackupConfig(data []byte) (config, error) {
	var cfg config
	if !utf8.Valid(data) || !backupObject(json.NewDecoder(bytes.NewReader(data)), "config") ||
		json.Unmarshal(data, &cfg) != nil || !validTime(cfg.UpdateTime) {
		return config{}, errors.New("повреждены настройки DNS в config.json")
	}
	for _, entry := range cfg.Rules {
		if !safeID.MatchString(entry.ID) {
			return config{}, errors.New("некорректный ID маршрута DNS")
		}
	}
	return cfg, nil
}

func attachBackupLists(lists []source, blobs map[string]string) error {
	ids := make(map[string]bool)
	counts := make(map[string]int)
	var total, count int
	for i := range lists {
		l := &lists[i]
		if !safeID.MatchString(l.ID) || ids[l.ID] || l.Name == "" || l.Name != strings.TrimSpace(l.Name) ||
			utf8.RuneCountInString(l.Name) > 120 || strings.IndexFunc(l.Name, unicode.IsControl) >= 0 ||
			len(l.Error) > 4096 || strings.IndexFunc(l.Error, unicode.IsControl) >= 0 {
			return fmt.Errorf("некорректные данные списка DNS %d", i+1)
		}
		ids[l.ID] = true
		if l.URL != "" && validURL(l.URL) != nil {
			return errURL
		}
		if l.Digest == "" && l.URL != "" && l.Count == 0 && l.Updated == "" {
			continue // A configured URL that has not been downloaded yet.
		}
		if l.Updated != "" {
			if _, err := time.Parse(time.RFC3339, l.Updated); err != nil {
				return fmt.Errorf("некорректная дата списка DNS %d", i+1)
			}
		}
		l.body = blobs[l.Digest]
		if l.body == "" || l.Count <= 0 || l.Count > maxRules {
			return fmt.Errorf("отсутствует или повреждён список DNS %d", i+1)
		}
		total += len(l.body)
		count += l.Count
		if total > maxTotalBytes || count > maxRules {
			return errors.New("превышен суммарный лимит фильтров DNS")
		}
		if _, ok := counts[l.Digest]; !ok {
			counts[l.Digest] = storedRuleCount(l.body)
		}
		if counts[l.Digest] != l.Count {
			return fmt.Errorf("повреждены правила списка DNS %d", i+1)
		}
	}
	if len(counts) != len(blobs) {
		return errors.New("архив содержит невостребованные списки DNS")
	}
	return nil
}

// Files contain the normalized records, without the original provider
// headers. Re-running normalize would misinterpret some AdGuard patterns.
func storedRuleCount(body string) int {
	if !utf8.ValidString(body) || !strings.HasSuffix(body, "\n") {
		return -1
	}
	count := 0
	for line := range strings.SplitSeq(strings.TrimSuffix(body, "\n"), "\n") {
		count++
		if count > maxRules || line == "" || len(line) > 8192 {
			return -1
		}
		if host, ok := strings.CutPrefix(line, "0.0.0.0 "); ok {
			if !validName(host) {
				return -1
			}
		} else if strings.HasPrefix(strings.TrimPrefix(line, "@@"), "<") || strings.IndexFunc(line, unicode.IsSpace) >= 0 ||
			strings.IndexFunc(line, unicode.IsControl) >= 0 || !dnsRule(line) {
			return -1
		}
	}
	return count
}
