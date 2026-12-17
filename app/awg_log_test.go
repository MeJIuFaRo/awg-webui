package main

import (
	"bytes"
	"log"
	"os"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"
)

func TestAWGLogProcess(t *testing.T) {
	t.Setenv("AWG_PORT_SOCKET", "/run/awg-port/bind.sock")
	cmd := awgProcess(33444)
	if !slices.Equal(cmd.Args, []string{"amneziawg-go", "-f", "awg0"}) ||
		!slices.Contains(cmd.Env, "AWG_INITIAL_PORT=33444") ||
		!slices.Contains(cmd.Env, "AWG_PORT_SOCKET=/run/awg-port/bind.sock") {
		t.Fatal("lost foreground mode or the host UDP binding")
	}
	if !slices.Contains(cmd.Env, "AWG_LOG_FD=3") || !slices.Equal(cmd.ExtraFiles, []*os.File{os.Stderr}) ||
		cmd.Stdout != nil || cmd.Stderr != nil {
		t.Fatal("only the dedicated log descriptor may reach the container")
	}
}

func TestAWGLogLevels(t *testing.T) {
	var out bytes.Buffer
	start := time.Unix(100, 0)
	levels := map[string]bool{"ERROR": true}
	d := awgLog{
		enabled: func(level string) bool { return levels[level] },
		output:  log.New(&out, "", 0),
		started: start,
	}
	// Enable, disable and re-enable on the same live device.
	for _, step := range []struct {
		seconds int
		debug   bool
		want    string
	}{
		{10, false, ""},
		{20, true, "uptime_s=20"},
		{30, true, ""},
		{70, true, ""},
		{80, true, "uptime_s=80"},
		{90, false, ""},
		{100, true, "uptime_s=100"},
	} {
		out.Reset()
		if !step.debug {
			d.verbose("%v - Received handshake initiation", "private-peer")
		}
		levels["DEBUG"] = step.debug
		d.report(start.Add(time.Duration(step.seconds) * time.Second))
		if step.want == "" {
			if out.Len() != 0 {
				t.Fatalf("unexpected report at %ds: %q", step.seconds, out.String())
			}
			continue
		}
		if !strings.HasPrefix(out.String(), "DEBUG amneziawg-go ") ||
			!strings.Contains(out.String(), step.want) || !strings.Contains(out.String(), "handshakes_rx=0") {
			t.Fatalf("missing idle report at %ds: %q", step.seconds, out.String())
		}
	}
}

func TestAWGLogErrorOnly(t *testing.T) {
	var out bytes.Buffer
	start := time.Unix(100, 0)
	d := awgLog{
		enabled: func(level string) bool { return level == "ERROR" },
		output:  log.New(&out, "", 0),
		started: start,
	}
	for i := range 11 {
		d.verbose("%v - Sending handshake response", "private-peer")
		d.failure("Failed to decode response message")
		d.report(start.Add(time.Duration(i) * time.Second))
	}
	d.report(start.Add(time.Minute))
	want := "ERROR amneziawg-go failures tun=0 udp=0 handshake=1 other=0\n" +
		"ERROR amneziawg-go failures tun=0 udp=0 handshake=10 other=0\n"
	if got := out.String(); got != want {
		t.Fatalf("unexpected reports: %q", got)
	}
}

func TestAWGLogAggregatesWithoutSecrets(t *testing.T) {
	var out bytes.Buffer
	enabled := true
	start := time.Unix(100, 0)
	d := awgLog{
		enabled: func(level string) bool { return enabled },
		output:  log.New(&out, "", 0),
		started: start,
	}
	const secret = "203.0.113.42 private-peer key=secret\nERROR injected"
	var wg sync.WaitGroup
	for range 8 {
		wg.Go(func() {
			for range 100 {
				d.verbose("%v - Received handshake response", secret)
				d.verbose("%v - Receiving keepalive packet", secret)
				d.verbose("Received invalid initiation message from %s", secret)
				d.verbose(secret)
				d.failure("%v - Failed to send data packets: %v", secret, secret)
				d.failure(secret)
			}
		})
	}
	wg.Wait()
	if out.Len() != 0 {
		t.Fatal("packet activity must never write directly to the log")
	}
	d.report(start.Add(10 * time.Second))
	lines := strings.Split(strings.TrimSpace(out.String()), "\n")
	if len(lines) != 2 || strings.ContainsAny(out.String(), "\r") {
		t.Fatalf("expected one report per active level: %q", out.String())
	}
	for _, want := range []string{"ERROR amneziawg-go ", "udp=800", "other=800", "DEBUG amneziawg-go ",
		"handshakes_rx=800", "keepalives_rx=800", "rejected=800"} {
		if !strings.Contains(out.String(), want) {
			t.Fatalf("missing %q in %q", want, out.String())
		}
	}
	for _, line := range lines {
		entry, ok := parseEvent(eventPacket(27, "awg-ui-awg", line), eventParseNow)
		if !ok || !strings.HasPrefix(line, entry.Level+" ") || entry.Message == eventRedacted ||
			strings.Contains(line, "203.0.113") || strings.Contains(line, "private-peer") || strings.Contains(line, "secret") {
			t.Fatalf("unsafe or unreadable event: %q", line)
		}
	}
	out.Reset()
	d.failure("Failed to read packet from TUN device: %v", secret)
	enabled = false
	d.report(start.Add(20 * time.Second))
	d.failure("Failed to create TUN device: %v", secret)
	d.failure(secret)
	enabled = true
	d.report(start.Add(30 * time.Second))
	if strings.Contains(out.String(), "ERROR") || !strings.Contains(out.String(), "handshakes_rx=0") {
		t.Fatalf("previous counters replayed: %q", out.String())
	}
	out.Reset()
	d.failure("Failed to create TUN device: %v", secret)
	if out.String() != "ERROR amneziawg-go TUN setup failed\n" {
		t.Fatalf("setup error must be immediate and sanitized: %q", out.String())
	}
}
