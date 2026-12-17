package main

import (
	"bufio"
	"bytes"
	"crypto/x509"
	"encoding/json"
	"fmt"
	"io"
	"os/exec"
	"strings"
	"sync"
	"sync/atomic"
	"time"
)

// Only HTTPS proxy sites write access records to the private stdout pipe.
// Remove request data at the source. Never forward the pipe to Docker.
const accessLog = ` log {
  output stdout
  format filter {
   wrap json
   request delete
   resp_headers delete
   user_id delete
  }
 }
`

type caddyLogs struct {
	output  io.Writer
	enabled func(string) bool
	status  [6]atomic.Uint64
}

func (c *caddyLogs) access(line []byte) {
	if !c.enabled("DEBUG") {
		return
	}
	var record struct{ Status int }
	if json.Unmarshal(line, &record) == nil && record.Status >= 100 && record.Status < 600 {
		c.status[record.Status/100].Add(1)
	}
}

// Preserve the fields used by the event collector, without copying Caddy's
// structured request data or arbitrary debug messages to the container log.
func (c *caddyLogs) runtime(line []byte) {
	var record struct {
		Level  string `json:"level"`
		Msg    string `json:"msg"`
		Error  string `json:"error,omitempty"`
		Logger string `json:"logger,omitempty"`
	}
	if err := json.Unmarshal(line, &record); err != nil {
		// The CLI can fail before the structured logger is initialized.
		if bytes.HasPrefix(line, []byte("Error:")) && c.enabled("ERROR") {
			fmt.Fprintf(c.output, "%s\n", line)
		}
		return
	}
	if strings.HasPrefix(record.Logger, "http.log.access") {
		return
	}
	if record.Level == "dpanic" || (record.Level == "" && record.Error != "") {
		record.Level = "error"
	}
	var level string
	switch strings.ToLower(record.Level) {
	case "info":
		level = "INFO"
	case "warn", "warning":
		level = "WARNING"
	case "error", "panic", "fatal":
		level = "ERROR"
	default:
		return
	}
	if c.enabled(level) {
		record.Logger = ""
		_ = json.NewEncoder(c.output).Encode(record)
	}
}

// Drain even oversized records. A scanner stopping at its token limit would
// eventually block writes and stall Caddy's request handlers.
func readCaddy(r io.Reader, consume func([]byte)) {
	in := bufio.NewReaderSize(r, 32*1024)
	skip := false
	for {
		line, more, err := in.ReadLine()
		if err != nil {
			return
		}
		if !more && !skip {
			consume(line)
		}
		skip = more
	}
}

func (c *caddyLogs) start(cmd *exec.Cmd) (<-chan error, error) {
	access, err := cmd.StdoutPipe()
	if err != nil {
		return nil, err
	}
	runtime, err := cmd.StderrPipe()
	if err != nil {
		access.Close()
		return nil, err
	}
	if err := cmd.Start(); err != nil {
		return nil, err
	}
	done := make(chan error, 1)
	go func() {
		var readers sync.WaitGroup
		readers.Go(func() { readCaddy(access, c.access) })
		readCaddy(runtime, c.runtime)
		readers.Wait()
		done <- cmd.Wait()
	}()
	return done, nil
}

func (c *caddyLogs) summary(probe func(time.Time) (*x509.Certificate, bool)) string {
	var status [6]uint64
	for i := range c.status {
		status[i] = c.status[i].Swap(0)
	}
	if !c.enabled("DEBUG") {
		return ""
	}
	start := time.Now()
	leaf, managed := probe(start)
	result := "unverified"
	if managed {
		result = "managed"
	} else if leaf == nil {
		result = "unavailable"
	}
	return fmt.Sprintf("TLS probe=%s duration_ms=%d HTTP responses 1xx=%d 2xx=%d 3xx=%d 4xx=%d 5xx=%d",
		result, time.Since(start).Milliseconds(), status[1], status[2], status[3], status[4], status[5])
}
