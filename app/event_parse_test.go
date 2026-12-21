package main

import (
	"fmt"
	"strings"
	"testing"
	"time"
	"unicode/utf8"
)

var eventParseNow = time.Date(2026, 12, 15, 11, 0, 0, 0, time.UTC)

const eventParseTimestamp = "2026-12-15T13:59:58.123456+03:00"

func eventPacket(pri int, tag, message string) []byte {
	return []byte(fmt.Sprintf("<%d>1 %s docker-host %s 123 %s - %s", pri, eventParseTimestamp, tag, tag, message))
}

func TestParseEventLevels(t *testing.T) {
	tests := []struct {
		service string
		pri     int
		input   string
		level   string
		message string
	}{
		{"awg", 27, "2026/12/15 10:59:58 AWG agent ready", "INFO", "AWG agent ready"},
		{"web", 27, "2026/12/15 10:59:58 /agent/health 200", "INFO", "/agent/health 200"},
		{"events", 27, "2026/12/15 10:59:58 traffic history unavailable: permission denied", "ERROR", "traffic history unavailable: permission denied"},
		{"awg", 27, "2026/12/15 10:59:58 WARP status refresh failed", "ERROR", "WARP status refresh failed"},
		{"awg", 27, "2026/12/15 10:59:58 DNS rollback pending", "WARNING", "DNS rollback pending"},
		{"awg", 27, "2026/12/15 10:59:58 INFO: служба DNS запущена", "INFO", "служба DNS запущена"},
		{"awg", 27, "2026/12/15 10:59:58 [WARN] using stale data", "WARNING", "using stale data"},
		{"unbound", 27, "[1797328798] unbound[1:0] notice: init module 0: subnetcache", "INFO", "init module 0: subnetcache"},
		{"unbound", 30, "[1797328798] unbound[1:0] error: outgoing TCP: connect: Permission denied", "ERROR", "outgoing TCP: connect: Permission denied"},
		{"warp", 27, "\x1b[32m2026-12-15T10:59:58Z INFO\x1b[0m\tinterface started", "INFO", "interface started"},
		{"warp", 30, "[WARNING] WARP handshake timeout", "WARNING", "WARP handshake timeout"},
		{"warp", 30, "Traceback (most recent call last):", "ERROR", "Traceback (most recent call last):"},
		{"web", 27, "\ufeffPANIC: unexpected state", "ERROR", "unexpected state"},
		{"edge", 27, `{"level":"info","ts":1797328798.2,"msg":"serving initial configuration","logger":"admin"}`, "INFO", "serving initial configuration"},
		{"edge", 27, "2026/12/15 10:59:58 TLS fallback: permission denied", "WARNING", "TLS fallback: permission denied"},
		{"edge", 30, `{"level":"error","msg":"could not acquire certificate","error":"challenge rejected"}`, "ERROR", "could not acquire certificate: challenge rejected"},
		{"edge", 30, `{"level":"debug","msg":"scheduling refresh","error":"scheduling refresh"}`, "DEBUG", "scheduling refresh"},
		{"edge", 27, `{"error":"challenge rejected"}`, "ERROR", "challenge rejected"},
		{"events", 31, "queued 1 update", "DEBUG", "queued 1 update"},
		{"events", 28, "disk almost full", "WARNING", "disk almost full"},
		{"events", 26, "database unexpectedly closed", "ERROR", "database unexpectedly closed"},
		{"events", 30, "panel address discovered", "INFO", "panel address discovered"},
		{"updater", 27, "DEBUG Update phase=queued", "DEBUG", "Update phase=queued"},
		{"updater", 27, "INFO Update phase=verify", "INFO", "Update phase=verify"},
		{"updater", 27, "INFO Update phase=pull", "INFO", "Update phase=pull"},
		{"updater", 27, "INFO Update phase=apply", "INFO", "Update phase=apply"},
		{"updater", 27, "INFO Update phase=health", "INFO", "Update phase=health"},
		{"updater", 27, "WARNING Update phase=rollback", "WARNING", "Update phase=rollback"},
		{"updater", 27, "WARNING Update phase=rolled_back", "WARNING", "Update phase=rolled_back"},
		{"updater", 27, "INFO Update phase=done", "INFO", "Update phase=done"},
		{"updater", 27, "ERROR Update phase=failed", "ERROR", "Update phase=failed"},
		{"updater", 27, "ERROR Update phase=manual", "ERROR", "Update phase=manual"},
		{"updater", 27, "INFO Update phase=ready", "INFO", "Update phase=ready"},
		{"updater", 27, "WARNING Update phase=rejected", "WARNING", "Update phase=rejected"},
	}
	for i, tc := range tests {
		t.Run(fmt.Sprintf("%s/%d", tc.service, i), func(t *testing.T) {
			e, ok := parseEvent(eventPacket(tc.pri, "awg-ui-"+tc.service, tc.input), eventParseNow)
			if !ok || e.Service != tc.service || e.Level != tc.level || e.Message != tc.message {
				t.Fatalf("got %#v, %v, want %s/%s %q", e, ok, tc.service, tc.level, tc.message)
			}
			if want := time.Date(2026, 12, 15, 10, 59, 58, 123000000, time.UTC).UnixMilli(); e.Time != want {
				t.Errorf("got time %d, want %d", e.Time, want)
			}
		})
	}
}

func TestParseEventRejectsUnexpectedUpdaterOutput(t *testing.T) {
	for _, message := range []string{
		"INFO Update phase=unknown",
		"INFO Update phase=verify discard-this",
		"INFO Update phase=verify\nINFO registry details discard-this",
		"ERROR Command failed: discard-this",
		"discard-this",
		`{"level":"info","msg":"Update phase=verify","environment":"discard-this"}`,
	} {
		if e, ok := parseEvent(eventPacket(27, "awg-ui-updater", message), eventParseNow); ok {
			t.Errorf("unexpected updater event %#v", e)
		}
	}
}

func TestParseEventTimestamp(t *testing.T) {
	for _, stamp := range []string{"-", "bad-date", "2026-02-31T10:59:58Z", "1970-01-01T00:00:00Z", "2026-12-15T11:30:00Z"} {
		t.Run(stamp, func(t *testing.T) {
			packet := strings.Replace(string(eventPacket(30, "awg-ui-awg", "started")), eventParseTimestamp, stamp, 1)
			e, ok := parseEvent([]byte(packet), eventParseNow)
			if !ok || e.Time != eventParseNow.UnixMilli() {
				t.Fatalf("got %#v, %v, want receive time", e, ok)
			}
		})
	}
}

func TestParseEventStructuredData(t *testing.T) {
	packet := strings.Replace(string(eventPacket(30, "awg-ui-events", "started")), " - ", ` [example@123 secret="ignore-me" sample="\]\"\\"][id] `, 1)
	e, ok := parseEvent([]byte(packet), eventParseNow)
	if !ok || e.Message != "started" {
		t.Fatalf("got %#v, %v, want message after structured data", e, ok)
	}
}

func TestParseEventRejectsInvalidPacket(t *testing.T) {
	const header = "2026-12-15T10:59:58Z docker-host awg-ui-awg 123 - "
	for _, packet := range []string{
		"2026/12/15 10:59:58 started",
		"<30>Dec 15 10:59:58 docker-host awg-ui-awg[123]: started",
		"<192>1 " + header + "- started",
		"<+30>1 " + header + "- started",
		"<030>1 " + header + "- started",
		"<30>2 " + header + "- started",
		"<30>1  " + header + "- started",
		"<30>1 " + header + "unknown started",
		"<30>1 " + header + "[unterminated started",
		"<30>1 " + header + `[bad value="unescaped]"] started`,
		"<30>1 " + header + "-",
		"<30>1 " + header + "- \t\x00",
		"<30>1 " + header + "- {\"nested\":{\"password\":\"secret\"}",
		"<30>1 " + header + `- {"nested":{"password":"secret"}}`,
		"<30>1 2026-12-15T10:59:58Z docker\x00host awg-ui-awg 123 - - started",
		"<30>1 2026-12-15T10:59:58Z docker-host awg-ui-awg 123 awg-ui-web - started",
		string(eventPacket(30, "awg-ui-awg-copy", "started")),
		string(eventPacket(30, "awg-ui-AWG", "started")),
		string(eventPacket(30, "awg-ui-updater-copy", "started")),
		string(eventPacket(30, "awg", "started")),
		"<30>1 2026-12-15T10:59:58Z docker-host spoof 123 awg-ui-awg - started",
	} {
		if e, ok := parseEvent([]byte(packet), eventParseNow); ok {
			t.Errorf("accepted %q as %#v", packet, e)
		}
	}
}

func TestParseEventRedactsSensitiveMessages(t *testing.T) {
	for _, message := range []string{
		`WEB_PASSWORD="discard-this entire value"`,
		`--password discard-this`,
		`pass` + "\x00" + `word: discard-this`,
		`Authorization: Bearer discard-this`,
		`Basic ZGlzY2FyZDp0aGlz`,
		`Proxy-Authorization: Digest username="discard-this"`,
		`set-cookie: session=discard-this; Path=/`,
		`refresh_token=discard-this`,
		`curl https://user:discard-this@example.test`,
		`https://example.test?access%5ftoken=discard-this`,
		`profile vpn://discard-this`,
		`clipboard: [Interface]` + "\n" + `Address = 10.1.1.4/32`,
		`Endpoint = example.test:51820`,
		`PrivateKey = discard-this`,
		`client_priv_key: discard-this`,
		`public key discard-this`,
		`PresharedKey = discard-this`,
		`-----BEGIN PRIVATE KEY-----`,
		`0123456789ABCDEFGHIJKLMNOPQRSTUVWXYZabcdef8=`,
		`0123456789ABCDEFGHIJKLMNOPQRSTUV`,
		`self-signed fallback active, SHA256 ` + strings.Repeat("a1", 32),
		`$argon2id$v=19$m=49152,t=3,p=1$c2FsdA$aGFzaA`,
		`panic: bad backing data {"Config":"discard-this"}`,
		`{"level":"error","msg":"failed request","error":"api_key=discard-this"}`,
		`{"level":"warning","msg":"failed request","password":"discard-this","request":{"headers":{"Cookie":["session=discard-this"]}}}`,
	} {
		e, ok := parseEvent(eventPacket(27, "awg-ui-edge", message), eventParseNow)
		if !ok || (e.Message != "[redacted]" && e.Message != "failed request") {
			t.Errorf("got %#v, %v, want a message without sensitive data", e, ok)
		}
	}
}

func TestParseEventProtectsBootstrapAndCaddyRequestData(t *testing.T) {
	for _, message := range []string{"short-password", "INFO short-password", "2026/12/15 10:59:58 [INFO] short-password", "legacy bootstrap value with spaces"} {
		e, ok := parseEvent(eventPacket(30, "awg-ui-web", message), eventParseNow)
		if !ok || e.Message != "[redacted]" {
			t.Errorf("unexpected web stdout event %#v, %v", e, ok)
		}
	}
	message := `{"level":"info","msg":"dial upstream","duration":0.002,"trace":"discard-trace","request":{"uri":"/?otp=discard-uri","headers":{"Cookie":["session=discard-cookie"]}}}`
	e, ok := parseEvent(eventPacket(27, "awg-ui-edge", message), eventParseNow)
	if !ok || e.Message != "dial upstream" {
		t.Fatalf("unexpected Caddy event %#v, %v", e, ok)
	}
	message = `{"level":"info","msg":"rejected GET /login?code=private-otp"}`
	e, ok = parseEvent(eventPacket(27, "awg-ui-edge", message), eventParseNow)
	if !ok || e.Message != "rejected GET /login?[redacted]" {
		t.Fatalf("unexpected Caddy event %#v, %v", e, ok)
	}
}

func TestParseEventCleansAndBoundsMessage(t *testing.T) {
	message := "\ufeff\x1b[32mINFO\x1b[0m: \x1b]0;title\x07Сообщение\tготово\x00\u200b\r\n" + strings.Repeat("ю", 2048)
	e, ok := parseEvent(eventPacket(27, "awg-ui-awg", message), eventParseNow)
	if !ok || e.Level != "INFO" || !strings.HasPrefix(e.Message, "Сообщение готово ") {
		t.Fatalf("got %#v, %v, want normalized message", e, ok)
	}
	if len(e.Message) < 2047 || len(e.Message) > 2048 || !utf8.ValidString(e.Message) {
		t.Fatalf("invalid message limit or UTF-8 after truncation, len=%d", len(e.Message))
	}
	message = strings.Repeat("boring message ", 200) + " password=discard-this"
	e, ok = parseEvent(eventPacket(27, "awg-ui-awg", message), eventParseNow)
	if !ok || e.Message != "[redacted]" {
		t.Fatal("redaction did not inspect the full message before truncation")
	}
}
