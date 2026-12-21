package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"
)

var eventServices = []string{"awg", "unbound", "web", "events", "edge", "warp", "updater"}
var eventLevels = []string{"ERROR", "WARNING", "INFO", "DEBUG"}

const (
	eventFiles   = 3
	maxEventLine = 16 << 10
)

type eventRecord struct {
	ID      int64  `json:"id"`
	Time    int64  `json:"time"`
	Service string `json:"service"`
	Level   string `json:"level"`
	Message string `json:"message"`
}

type loggingSettings struct {
	Levels   []string `json:"levels"`
	Rotation string   `json:"rotation"`
	SizeMB   int      `json:"sizeMB"`
	Hours    int      `json:"hours"`
}

func (s loggingSettings) valid() bool {
	if len(s.Levels) == 0 || len(s.Levels) > len(eventLevels) ||
		(s.Rotation != "size" && s.Rotation != "time") || s.SizeMB < 1 || s.SizeMB > 100 || s.Hours < 1 || s.Hours > 168 {
		return false
	}
	for i, level := range s.Levels {
		if !slices.Contains(eventLevels, level) || slices.Contains(s.Levels[:i], level) {
			return false
		}
	}
	return true
}

type journalConfig struct {
	Logging loggingSettings   `json:"logging"`
	Clock   clockSettings     `json:"clock"`
	Zones   map[string]string `json:"zones,omitempty"`
}

type journal struct {
	traffic      trafficHistory
	mu           sync.Mutex
	dir, zone    string
	config       journalConfig
	clock        *panelClock
	files        []string // oldest first
	started      time.Time
	size, lastID int64
	readers      chan struct{}
	levelFile    string
	received     uint64
	stored       uint64
}

func (j *journal) effective(c clockSettings) clockSettings {
	if c.TimeZone == "" {
		c.TimeZone = j.zone
	}
	return c
}

func openJournal(dir, zone string) (*journal, error) {
	cfg := journalConfig{
		Logging: loggingSettings{Levels: []string{"ERROR", "WARNING"}, Rotation: "size", SizeMB: 10, Hours: 24},
		Clock:   defaultClockSettings(),
	}
	cfg.Clock.TimeZone = zone
	if validateClock(cfg.Clock) != nil {
		zone = "UTC"
	}
	// The empty override always follows TZ, including after a Compose change.
	cfg.Clock.TimeZone = ""
	data, err := os.ReadFile(filepath.Join(dir, "settings.json"))
	if err == nil {
		if err = json.Unmarshal(data, &cfg); err != nil {
			return nil, err
		}
	} else if !os.IsNotExist(err) {
		return nil, err
	}
	j := &journal{dir: dir, zone: zone, config: cfg, readers: make(chan struct{}, 2)}
	if !cfg.Logging.valid() || validateClock(j.effective(cfg.Clock)) != nil {
		return nil, errors.New("invalid event settings")
	}
	j.clock = newPanelClock(j.effective(cfg.Clock))
	paths, err := filepath.Glob(filepath.Join(dir, "events-*.jsonl"))
	if err != nil {
		return nil, err
	}
	for _, p := range paths {
		key := strings.TrimSuffix(strings.TrimPrefix(filepath.Base(p), "events-"), ".jsonl")
		id, err := strconv.ParseInt(key, 10, 64)
		if err != nil || len(key) != 20 || id <= 0 {
			continue
		}
		info, err := os.Lstat(p)
		if err != nil {
			return nil, err
		}
		if !info.Mode().IsRegular() {
			return nil, errors.New("invalid journal file")
		}
		j.files = append(j.files, p)
		j.started = time.UnixMicro(id)
		j.size = info.Size()
		j.lastID = id
	}
	if err := j.trim(); err != nil {
		return nil, err
	}
	if len(j.files) > 0 {
		// Retain a monotonic pagination cursor even if the host clock moved back.
		page, err := j.page(context.Background(), eventQuery{limit: 1})
		if err != nil {
			return nil, err
		}
		if len(page.Events) > 0 {
			j.lastID = max(j.lastID, page.Events[0].ID)
		}
	}
	return j, nil
}

func (j *journal) trim() error {
	for len(j.files) > eventFiles {
		if err := os.Remove(j.files[0]); err != nil {
			return err
		}
		j.files = j.files[1:]
	}
	return nil
}

// Filter before serializing or opening any log file. Rotation happens at
// the next accepted line. An idle service never generates empty archives.
func (j *journal) write(e eventRecord, now time.Time) error {
	j.mu.Lock()
	defer j.mu.Unlock()
	policy := j.config.Logging
	j.received++
	if !slices.Contains(policy.Levels, e.Level) {
		return nil
	}
	e.ID = max(now.UnixMicro(), j.lastID+1)
	raw, err := json.Marshal(e)
	if err != nil {
		return err
	}
	raw = append(raw, '\n')
	if len(raw) > maxEventLine {
		return errors.New("event exceeds line limit")
	}
	limit := int64(policy.SizeMB) << 20
	expired := false
	if policy.Rotation == "time" {
		limit = 100 << 20
		expired = now.Sub(j.started) >= time.Duration(policy.Hours)*time.Hour
	}
	fresh := len(j.files) == 0 || j.size+int64(len(raw)) > limit || expired
	var name string
	flags := os.O_WRONLY | os.O_APPEND
	if fresh {
		name = filepath.Join(j.dir, fmt.Sprintf("events-%020d.jsonl", e.ID))
		flags |= os.O_CREATE | os.O_EXCL
	} else {
		name = j.files[len(j.files)-1]
	}
	f, err := os.OpenFile(name, flags, 0600)
	if err != nil {
		return err
	}
	if fresh {
		j.files = append(j.files, name)
		j.started = now
		j.size = 0
	}
	j.lastID = e.ID
	n, err := f.Write(raw)
	j.size += int64(n)
	if err == nil {
		j.stored++
	}
	return errors.Join(err, f.Close(), j.trim())
}

type eventQuery struct {
	before int64
	limit  int
}

func queryEvents(v url.Values) (eventQuery, error) {
	q := eventQuery{limit: 100}
	var err error
	if v.Has("limit") {
		q.limit, err = strconv.Atoi(v.Get("limit"))
	}
	if err == nil && v.Has("before") {
		q.before, err = strconv.ParseInt(v.Get("before"), 10, 64)
	}
	if err != nil || q.limit < 1 || q.limit > 200 || (v.Has("before") && q.before < 1) {
		return q, errors.New("invalid event query")
	}
	return q, nil
}

type eventPage struct {
	Events   []eventRecord `json:"events"`
	Services []string      `json:"services"`
	More     bool          `json:"more"`
}

func (j *journal) snapshot() ([]*os.File, error) {
	j.mu.Lock()
	defer j.mu.Unlock()
	var files []*os.File
	for i := len(j.files) - 1; i >= 0; i-- {
		f, err := os.Open(j.files[i])
		if err != nil {
			return files, err
		}
		files = append(files, f)
	}
	return files, nil
}

func (j *journal) page(ctx context.Context, q eventQuery) (eventPage, error) {
	page := eventPage{Events: []eventRecord{}, Services: eventServices}
	select {
	case j.readers <- struct{}{}:
		defer func() { <-j.readers }()
	case <-ctx.Done():
		return page, ctx.Err()
	}
	// Open all files under the lock, then let rotation and ingestion continue
	// while readers use their own descriptors. Never read a whole archive into RAM.
	files, err := j.snapshot()
	for _, f := range files {
		defer f.Close()
	}
	if err != nil {
		return page, err
	}
	for _, f := range files {
		err := readEvents(ctx, f, func(e eventRecord) bool {
			if q.before > 0 && e.ID >= q.before {
				return true
			}
			if len(page.Events) >= q.limit {
				page.More = true
				return false
			}
			page.Events = append(page.Events, e)
			return true
		})
		if err != nil || page.More {
			return page, err
		}
	}
	return page, nil
}

func readEvents(ctx context.Context, f *os.File, visit func(eventRecord) bool) error {
	end, err := f.Seek(0, io.SeekEnd)
	if err != nil {
		return err
	}
	const block = 64 << 10
	buf := make([]byte, block+maxEventLine)
	carry := 0
	for end > 0 {
		if err := ctx.Err(); err != nil {
			return err
		}
		n := int(min(end, block))
		end -= int64(n)
		copy(buf[n:], buf[:carry])
		if _, err = f.ReadAt(buf[:n], end); err != nil {
			return err
		}
		chunk := buf[:n+carry]
		for len(chunk) > 0 {
			i := bytes.LastIndexByte(chunk, '\n')
			if i < 0 && end > 0 {
				break
			}
			line := chunk[i+1:]
			var rec eventRecord
			if len(line) > 0 && json.Unmarshal(line, &rec) == nil && rec.ID > 0 && !visit(rec) {
				return nil
			}
			if i < 0 {
				return nil
			}
			chunk = chunk[:i]
		}
		carry = len(chunk)
		if carry > maxEventLine {
			return errors.New("invalid journal line length")
		}
	}
	return nil
}
