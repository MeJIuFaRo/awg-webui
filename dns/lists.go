package main

import (
	"context"
	"errors"
	"fmt"
	"log"
	"slices"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"
)

var (
	errListMissing = errors.New("список DNS не найден")
	errListChanged = errors.New("список уже изменён, обновите страницу")
)

func findList(lists []source, id string) int {
	return slices.IndexFunc(lists, func(l source) bool { return l.ID == id })
}

func (s *service) prepare(ctx context.Context, item source, text string) (source, error) {
	if item.URL != "" {
		var err error
		text, err = s.fetch(ctx, item.URL, maxSourceBytes)
		if err != nil {
			return item, err
		}
	}
	body, count, err := normalize(text, item.URL)
	if err != nil {
		return item, err
	}
	item.body, item.Digest, item.Count = body, digest(body), count
	item.Error, item.Updated = "", time.Now().UTC().Format(time.RFC3339)
	return item, nil
}

type listPatch struct {
	Name    *string `json:"name"`
	URL     *string `json:"url"`
	Text    *string `json:"text"`
	Enabled *bool   `json:"enabled"`
}

func (s *service) setList(ctx context.Context, id string, patch listPatch) error {
	generation := s.restored.Load()
	item := source{ID: newID(), Enabled: true}
	if id != "" {
		lists := s.current().cfg.Lists
		i := findList(lists, id)
		if i < 0 {
			return errListMissing
		}
		item = lists[i]
	}
	original := item
	if patch.Name != nil {
		item.Name = strings.TrimSpace(*patch.Name)
	}
	if item.Name == "" || utf8.RuneCountInString(item.Name) > 120 || strings.IndexFunc(item.Name, unicode.IsControl) >= 0 {
		return errors.New("укажите название списка длиной до 120 символов")
	}
	if patch.Enabled != nil {
		item.Enabled = *patch.Enabled
	}
	var text, rawURL string
	if patch.URL != nil {
		rawURL = strings.TrimSpace(*patch.URL)
	}
	if patch.Text != nil {
		text = *patch.Text
	}
	if rawURL != "" && text != "" {
		return errors.New("укажите один источник списка — URL или текст")
	}
	if rawURL != "" || text != "" {
		item.URL = rawURL
		var err error
		item, err = s.prepare(ctx, item, text)
		if err != nil {
			return err
		}
	} else if id == "" || (patch.URL != nil && item.URL != "") || patch.Text != nil {
		return errors.New("укажите непустой URL или текст списка")
	}
	return s.change(func(cfg *config) error {
		if generation != s.restored.Load() {
			return errListChanged
		}
		if id == "" {
			if len(cfg.Lists) >= 32 {
				return errors.New("допустимо до 32 списков")
			}
			cfg.Lists = append(cfg.Lists, item)
			return nil
		}
		i := findList(cfg.Lists, id)
		if i < 0 || cfg.Lists[i] != original {
			return errListChanged
		}
		cfg.Lists[i] = item
		return nil
	}, false)
}

func (s *service) order(ids []string) error {
	return s.change(func(cfg *config) error {
		if len(ids) != len(cfg.Lists) {
			return errors.New("укажите все списки в нужном порядке")
		}
		seen := make(map[string]bool)
		ordered := make([]source, 0, len(ids))
		for _, id := range ids {
			i := findList(cfg.Lists, id)
			if i < 0 || seen[id] {
				return errors.New("неизвестный или повторяющийся ID списка")
			}
			seen[id] = true
			ordered = append(ordered, cfg.Lists[i])
		}
		cfg.Lists = ordered
		return nil
	}, false)
}

// Serialize refreshes, but allow edits and DNS queries while fetching.
// Each list has a separate commit. On validation or capacity errors only
// the error field changes, preserving that source's last working snapshot.
func (s *service) refresh(ctx context.Context, id string, onlyMissing bool) error {
	if !s.refreshing.TryLock() {
		return errors.New("списки DNS уже обновляются")
	}
	defer s.refreshing.Unlock()
	generation := s.restored.Load()
	lists := s.current().cfg.Lists
	if id != "" {
		i := findList(lists, id)
		if i < 0 {
			return errListMissing
		}
		if lists[i].URL == "" {
			return errors.New("у этого списка нет URL для обновления")
		}
		lists = lists[i : i+1]
	}
	var lastErr error
	for _, old := range lists {
		if generation != s.restored.Load() {
			return errListChanged
		}
		if old.URL == "" || (onlyMissing && old.Count > 0) {
			continue
		}
		if ctx.Err() != nil {
			return errors.New("обновление списков прервано")
		}
		next, err := s.prepare(ctx, old, "")
		publish := func(cfg *config) error {
			i := findList(cfg.Lists, old.ID)
			if generation != s.restored.Load() || i < 0 || cfg.Lists[i] != old {
				return errListChanged
			}
			cfg.Lists[i] = next
			return nil
		}
		if err == nil {
			err = s.change(publish, false)
		}
		if err != nil {
			next = old
			next.Error = err.Error()
			if err := s.change(publish, false); err != nil {
				lastErr = fmt.Errorf("%s: %w", old.Name, err)
			}
		}
	}
	return lastErr
}

func (s *service) schedule(ctx context.Context, zone *time.Location) {
	ticker := time.NewTicker(15 * time.Second)
	defer ticker.Stop()
	first, lastDay := true, ""
	for {
		cfg := s.current().cfg
		now := time.Now().In(zone)
		day := now.Format("2006-01-02")
		due := day != lastDay && now.Format("15:04") == cfg.UpdateTime
		if cfg.AutoUpdate && (first || due) {
			if due {
				lastDay = day
			}
			if err := s.refresh(ctx, "", !due); err != nil {
				log.Printf("обновление DNS: %v", err)
			}
		}
		first = false
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
		}
	}
}
