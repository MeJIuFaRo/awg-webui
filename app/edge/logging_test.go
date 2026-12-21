package main

import (
	"bytes"
	"crypto/x509"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"strings"
	"testing"
	"time"
)

func TestCaddyDiagnosticsSwitchInPlace(t *testing.T) {
	debug := false
	var output bytes.Buffer
	logs := caddyLogs{output: &output, enabled: func(level string) bool { return level == "DEBUG" && debug }}
	probes := 0
	probe := func(time.Time) (*x509.Certificate, bool) {
		probes++
		return &x509.Certificate{Raw: []byte("secret-certificate")}, true
	}
	const event = `{"level":"info","logger":"http.log.access.log0","msg":"secret-msg","status":200,"request":{"remote_ip":"192.0.2.1","uri":"/secret","headers":{"Authorization":["secret"]}},"resp_headers":{"Set-Cookie":["secret"]}}`
	logs.access([]byte(event))
	if got := logs.summary(probe); got != "" || probes != 0 {
		t.Fatal("disabled diagnostics performed a TLS handshake or emitted a report")
	}
	logs.access([]byte(event))
	debug = true
	for range 2000 {
		logs.access([]byte(event))
	}
	for _, line := range []string{
		`{"status":401}`, `{"status":503}`, `{"status":99}`, `{"status":600}`, `{"status":"200"}`, "{",
	} {
		logs.access([]byte(line))
	}
	logs.runtime([]byte(event))
	logs.runtime([]byte(`{"level":"debug","msg":"secret-private-key","error":"secret-request"}`))
	got := logs.summary(probe)
	if probes != 1 || output.Len() != 0 || !strings.Contains(got, "TLS probe=managed") ||
		!strings.Contains(got, "1xx=0 2xx=2000 3xx=0 4xx=1 5xx=1") ||
		strings.Contains(got, "secret") || strings.Contains(got, "192.0.2.1") {
		t.Fatalf("unexpected report %q or unaggregated output %q", got, output.String())
	}
	logs.access([]byte(event))
	debug = false
	if got := logs.summary(probe); got != "" || probes != 1 {
		t.Fatal("diagnostics continued after disabling DEBUG")
	}
	debug = true
	got = logs.summary(func(time.Time) (*x509.Certificate, bool) { return nil, false })
	if !strings.Contains(got, "probe=unavailable") || !strings.Contains(got, "2xx=0") {
		t.Fatalf("unexpected report after reenabling DEBUG: %q", got)
	}
}

func TestCaddyRuntimeFiltersWithoutLosingLaterRecords(t *testing.T) {
	var out bytes.Buffer
	allow := "ERROR"
	logs := caddyLogs{output: &out, enabled: func(level string) bool { return level == allow }}
	const failure = `{"level":"error","msg":"could not obtain certificate","error":"challenge failed","request":{"uri":"/secret"},"resp_headers":{"Set-Cookie":["secret"]}}`
	const warning = `{"level":"warn","msg":"admin endpoint disabled"}`
	readCaddy(strings.NewReader(strings.Repeat("x", 100000)+failure+"\n"+warning+"\n"+failure+"\n"), logs.runtime)
	if want := "{\"level\":\"error\",\"msg\":\"could not obtain certificate\",\"error\":\"challenge failed\"}\n"; out.String() != want {
		t.Fatalf("unexpected runtime logs %q", out.String())
	}
	out.Reset()
	allow = "WARNING"
	logs.runtime([]byte(warning))
	logs.runtime([]byte(failure))
	if out.String() != warning+"\n" {
		t.Fatalf("wrong level after changing selection: %q", out.String())
	}
	out.Reset()
	allow = "INFO"
	logs.runtime([]byte(`{"level":"info","logger":"http.log.access.log0","msg":"handled request"}`))
	logs.runtime([]byte(`{"level":"info","logger":"admin","msg":"serving initial configuration"}`))
	if out.String() != `{"level":"info","msg":"serving initial configuration"}`+"\n" {
		t.Fatalf("unexpected access log or missing startup message: %q", out.String())
	}
}

func TestCaddyPipesDrainBeforeWait(t *testing.T) {
	if os.Getenv("AWG_TEST_CADDY_PIPES") == "1" {
		for range 2000 {
			fmt.Fprintln(os.Stdout, `{"status":204,"request":"secret"}`)
			fmt.Fprintln(os.Stderr, `{"level":"debug","msg":"secret"}`)
		}
		fmt.Fprintln(os.Stderr, `{"level":"info","msg":"stopped"}`)
		return
	}
	var out bytes.Buffer
	logs := caddyLogs{output: &out, enabled: func(string) bool { return true }}
	cmd := exec.Command(os.Args[0], "-test.run=^TestCaddyPipesDrainBeforeWait$")
	cmd.Env = append(os.Environ(), "AWG_TEST_CADDY_PIPES=1")
	done, err := logs.start(cmd)
	if err != nil {
		t.Fatal(err)
	}
	select {
	case err := <-done:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(10 * time.Second):
		_ = cmd.Process.Kill()
		t.Fatal("blocked on Caddy output")
	}
	if logs.status[2].Load() != 2000 || out.String() != `{"level":"info","msg":"stopped"}`+"\n" {
		t.Fatalf("unexpected Caddy output or status count: %q, %d", out.String(), logs.status[2].Load())
	}
}

func TestCaddyProxyLogging(t *testing.T) {
	s := testSite(t, "vpn.example.org", primaryCA)
	for _, cfg := range []string{s.normal, s.backupConfig} {
		if !strings.Contains(cfg, "admin off") || strings.Contains(cfg, "\n debug") || strings.Count(cfg, accessLog) != 1 {
			t.Fatal("unexpected Caddy logging or admin configuration")
		}
	}
}

func TestCaddyAdapterLoggingWithLAN(t *testing.T) {
	if _, err := exec.LookPath("caddy"); err != nil {
		t.Skip("Caddy is not available for adapter validation")
	}
	s := testSite(t, "vpn.example.org", primaryCA)
	if err := s.prepareConfigs([]string{"10.0.0.8"}, time.Now()); err != nil {
		t.Fatal(err)
	}
	for _, cfg := range []string{s.normal, s.backupConfig} {
		var doc struct {
			Admin   struct{ Disabled bool }
			Logging struct {
				Logs map[string]struct {
					Writer  struct{ Output string }
					Encoder struct {
						Fields map[string]struct{ Filter string }
					}
				}
			}
		}
		if err := json.Unmarshal([]byte(cfg), &doc); err != nil {
			t.Fatal(err)
		}
		n := 0
		for _, logger := range doc.Logging.Logs {
			if logger.Writer.Output == "stdout" {
				n++
				for _, field := range []string{"request", "resp_headers", "user_id"} {
					if logger.Encoder.Fields[field].Filter != "delete" {
						t.Errorf("missing Caddy filter for %s", field)
					}
				}
			}
		}
		if !doc.Admin.Disabled || n != 2 {
			t.Fatalf("unexpected Caddy admin state or number of HTTPS access logs: %t, %d", doc.Admin.Disabled, n)
		}
	}
}
