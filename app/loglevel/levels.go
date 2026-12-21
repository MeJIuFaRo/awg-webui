// Package loglevel reads the small, read-only policy published by events.
// It deliberately has no dependencies outside the standard library: the
// tunnel process is built in a separate Go module.
package loglevel

import (
	"bytes"
	"encoding/json"
	"io"
	"log"
	"os"
	"sync"
	"sync/atomic"
	"time"
)

// File returns the policy path for both dedicated and grouped mounts.
func File() string {
	if _, err := os.Stat("/run/awg-logging"); os.IsNotExist(err) {
		return "/vol/events_data/logging/levels.json"
	}
	return "/run/awg-logging/levels.json"
}

const (
	errLevel uint32 = 1 << iota
	warnLevel
	infoLevel
	debugLevel
	defaults = errLevel | warnLevel
)

var (
	mask atomic.Uint32
	once sync.Once
)

func init() { mask.Store(defaults) }

func bit(level string) uint32 {
	switch level {
	case "ERROR":
		return errLevel
	case "WARNING":
		return warnLevel
	case "INFO":
		return infoLevel
	case "DEBUG":
		return debugLevel
	}
	return 0
}

func read(path string) uint32 {
	data, err := os.ReadFile(path)
	if err != nil || len(data) > 256 {
		return defaults
	}
	var policy struct {
		Levels []string `json:"levels"`
	}
	if json.Unmarshal(data, &policy) != nil || len(policy.Levels) == 0 {
		return defaults
	}
	var next uint32
	for _, level := range policy.Levels {
		flag := bit(level)
		if flag == 0 || next&flag != 0 {
			return defaults
		}
		next |= flag
	}
	return next
}

// Start is called once per long-running process, never by CLI health checks.
func Start() {
	once.Do(func() {
		path := File()
		mask.Store(read(path))
		log.SetFlags(0) // Docker supplies the timestamp and container tag.
		log.SetOutput(filtered{log.Writer()})
		go func() {
			ticker := time.NewTicker(time.Second)
			for range ticker.C {
				mask.Store(read(path))
			}
		}()
	})
}

func Enabled(level string) bool { return mask.Load()&bit(level) != 0 }

type filtered struct{ io.Writer }

func (w filtered) Write(p []byte) (int, error) {
	// Legacy unlabelled messages still go through the collector's classifier.
	name, _, _ := bytes.Cut(p, []byte(" "))
	if flag := bit(string(name)); flag != 0 && mask.Load()&flag == 0 {
		return len(p), nil
	}
	return w.Writer.Write(p)
}

func Debugf(format string, args ...any) {
	if Enabled("DEBUG") {
		log.Printf("DEBUG "+format, args...)
	}
}

func Infof(format string, args ...any) {
	if Enabled("INFO") {
		log.Printf("INFO "+format, args...)
	}
}

// Diagnostics runs the measurement at activation and then at a bounded rate.
// Only the long-running worker calls this, once during initialization.
func Diagnostics(measure func()) {
	go func() {
		ticker := time.NewTicker(time.Second)
		var next time.Time
		for now := range ticker.C {
			if !Enabled("DEBUG") {
				next = time.Time{}
			} else if !now.Before(next) {
				measure()
				next = now.Add(30 * time.Second)
			}
		}
	}()
}
