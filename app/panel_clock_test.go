package main

import (
	"context"
	"encoding/binary"
	"errors"
	"net/netip"
	"testing"
	"time"
)

func TestPanelClockSettings(t *testing.T) {
	cfg := defaultClockSettings()
	if cfg.TimeZone != "UTC" || cfg.NTPEnabled || cfg.NTPServer != "time.cloudflare.com" {
		t.Fatalf("unexpected defaults: %+v", cfg)
	}
	for _, zone := range []string{"UTC", "Europe/Moscow", "Asia/Kathmandu"} {
		candidate := cfg
		candidate.TimeZone = zone
		if err := validateClock(candidate); err != nil {
			t.Errorf("valid zone %q: %v", zone, err)
		}
	}
	for _, zone := range []string{"", "Local", "Europe/DoesNotExist", "right/UTC", "Europe//Moscow", "./UTC", "../UTC", "/etc/localtime"} {
		candidate := cfg
		candidate.TimeZone = zone
		if err := validateClock(candidate); err == nil {
			t.Errorf("invalid zone %q accepted", zone)
		}
	}
	for _, server := range []string{"time.cloudflare.com", "time.google.com", "pool.ntp.org"} {
		candidate := cfg
		candidate.NTPServer = server
		if err := validateClock(candidate); err != nil {
			t.Errorf("valid NTP server %q: %v", server, err)
		}
	}
	for _, server := range []string{"", "localhost", "time.google.com:123", "time.google.com.", "203.0.113.1", "evil.example"} {
		candidate := cfg
		candidate.NTPServer = server
		if err := validateClock(candidate); err == nil {
			t.Errorf("invalid server %q accepted", server)
		}
	}
}

func TestPanelClockSyncStatus(t *testing.T) {
	cfg := defaultClockSettings()
	clock := newPanelClock(cfg)
	if err := clock.syncNow(context.Background()); !errors.Is(err, errClockNTPDisabled) {
		t.Fatalf("disabled sync returned %v", err)
	}
	cfg.NTPEnabled = true
	clock.configure(cfg)
	clock.query = func(context.Context, string) (time.Duration, error) {
		return 2 * time.Second, nil
	}
	before := time.Now().UnixMilli()
	if err := clock.syncNow(context.Background()); err != nil {
		t.Fatal(err)
	}
	got := clock.status()
	after := time.Now().UnixMilli()
	syncTime := got["lastSyncMs"].(int64)
	now := got["nowMs"].(int64)
	if got["offsetMs"] != int64(2000) || syncTime < before || syncTime > after ||
		now < before+2000 || now > after+2000 || got["error"] != "" || got["syncing"] != false {
		t.Fatalf("unexpected status after sync: %+v", got)
	}

	clock.query = func(context.Context, string) (time.Duration, error) {
		return 0, errors.New("internal address 10.1.2.3")
	}
	if err := clock.sync(context.Background(), true); err != nil {
		t.Fatalf("background poll repeated the recent manual sync: %v", err)
	}
	if err := clock.syncNow(context.Background()); !errors.Is(err, errClockNTPUnavailable) {
		t.Fatalf("internal error leaked: %v", err)
	}
	got = clock.status()
	if got["error"] != errClockNTPUnavailable.Error() || got["offsetMs"] != int64(2000) || got["lastSyncMs"] != syncTime {
		t.Fatalf("failure replaced the last successful correction: %+v", got)
	}

	cfg.TimeZone = "Europe/Moscow"
	clock.configure(cfg)
	got = clock.status()
	if got["timeZone"] != cfg.TimeZone || got["offsetMs"] != int64(2000) || got["lastSyncMs"] != syncTime {
		t.Fatalf("timezone change replaced the last successful correction: %+v", got)
	}
	cfg.NTPServer = "time.google.com"
	clock.configure(cfg)
	got = clock.status()
	if got["offsetMs"] != int64(0) || got["lastSyncMs"] != int64(0) || got["error"] != "" {
		t.Fatalf("server change kept the previous correction: %+v", got)
	}
}

type panelClockWaitContext struct {
	context.Context
	waiting chan struct{}
}

func (c panelClockWaitContext) Done() <-chan struct{} {
	select {
	case c.waiting <- struct{}{}:
	default:
	}
	return c.Context.Done()
}

func awaitClockTest[T any](t *testing.T, events <-chan T) T {
	t.Helper()
	select {
	case result := <-events:
		return result
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for clock")
		var zero T
		return zero
	}
}

func TestPanelClockSharedSync(t *testing.T) {
	cfg := defaultClockSettings()
	cfg.NTPEnabled = true
	clock := newPanelClock(cfg)
	started := make(chan string, 2)
	release := make(chan struct{})
	clock.query = func(ctx context.Context, server string) (time.Duration, error) {
		started <- server
		select {
		case <-ctx.Done():
			return 0, ctx.Err()
		case <-release:
			return time.Second, nil
		}
	}

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	first := make(chan error, 1)
	go func() { first <- clock.syncNow(ctx) }()
	if got := awaitClockTest(t, started); got != cfg.NTPServer {
		t.Fatalf("queried %q", got)
	}
	second := make(chan error, 1)
	waiting := make(chan struct{}, 1)
	go func() { second <- clock.syncNow(panelClockWaitContext{context.Background(), waiting}) }()
	awaitClockTest(t, waiting)
	if clock.status()["syncing"] != true {
		t.Fatal("pending request is missing from status")
	}
	cancel()
	if err := awaitClockTest(t, first); !errors.Is(err, context.Canceled) {
		t.Fatalf("canceled waiter got %v", err)
	}
	close(release)
	if err := awaitClockTest(t, second); err != nil {
		t.Fatalf("shared sync failed: %v", err)
	}
	if len(started) != 0 {
		t.Fatal("concurrent caller opened another exchange")
	}
}

func TestPanelClockBackgroundReconfiguration(t *testing.T) {
	cfg := defaultClockSettings()
	cfg.NTPEnabled = true
	clock := newPanelClock(cfg)
	initial := cfg.NTPServer
	started := make(chan string, 2)
	clock.query = func(ctx context.Context, server string) (time.Duration, error) {
		started <- server
		if server == initial {
			<-ctx.Done()
			// A stale response must be ignored even if it succeeded before cancellation took effect.
			return 90 * time.Second, nil
		}
		return time.Second, nil
	}
	ctx, cancel := context.WithCancel(context.Background())
	stopped := make(chan struct{})
	go func() {
		clock.run(ctx)
		close(stopped)
	}()
	defer func() {
		cancel()
		awaitClockTest(t, stopped)
	}()
	if got := awaitClockTest(t, started); got != initial {
		t.Fatalf("startup queried %q", got)
	}
	cfg.NTPServer = "time.google.com"
	clock.configure(cfg)
	if got := awaitClockTest(t, started); got != cfg.NTPServer {
		t.Fatalf("change queried %q", got)
	}
	if err := clock.syncNow(ctx); err != nil {
		t.Fatal(err)
	}
	if got := clock.status()["offsetMs"]; got != int64(1000) {
		t.Fatalf("stale sync overwrote the current correction: %v", got)
	}
	cfg.NTPEnabled = false
	clock.configure(cfg)
	got := clock.status()
	if got["offsetMs"] != int64(0) || got["lastSyncMs"] != int64(0) || got["syncing"] != false {
		t.Fatalf("disabled clock retained synchronization: %+v", got)
	}
}

func TestPanelNTPPinsPublicAddress(t *testing.T) {
	pin := netip.MustParseAddr("2606:4700::123")
	internal := []netip.Addr{
		netip.MustParseAddr("127.0.0.1"),
		netip.MustParseAddr("192.168.1.1"),
		netip.MustParseAddr("100.64.0.1"),
		netip.MustParseAddr("::ffff:10.1.2.3"),
		netip.MustParseAddr("fe80::1%eth0"),
		netip.MustParseAddr("fd00::1"),
		netip.MustParseAddr("2001:db8::1"),
	}
	resolved := 0
	exchanged := 0
	resolve := func(_ context.Context, network, host string) ([]netip.Addr, error) {
		resolved++
		if network != "ip" || host != "time.cloudflare.com." {
			t.Fatalf("unexpected lookup %q %q", network, host)
		}
		return append(internal, pin), nil
	}
	exchange := func(_ context.Context, addr netip.Addr) (time.Duration, error) {
		exchanged++
		if addr != pin {
			t.Fatalf("unexpected destination %v", addr)
		}
		return 2 * time.Second, nil
	}
	if _, err := samplePanelNTP(context.Background(), "attacker.example", resolve, exchange); err == nil {
		t.Fatal("unexpected success for a hostname outside the allowlist")
	}
	if resolved != 0 || exchanged != 0 {
		t.Fatal("rejected hostname triggered I/O")
	}
	offset, err := samplePanelNTP(context.Background(), "time.cloudflare.com", resolve, exchange)
	if err != nil || offset != 2*time.Second || resolved != 1 || exchanged != 1 {
		t.Fatalf("offset=%v err=%v lookups=%d exchanges=%d", offset, err, resolved, exchanged)
	}
}

func TestPanelNTPResponse(t *testing.T) {
	// Cross the NTP seconds field rollover in February 2036.
	t1 := time.Unix(1<<32-2208988800-1, 980000000)
	t4 := t1.Add(100 * time.Millisecond)
	const nonce = uint64(0x0123456789abcdef)
	base := make([]byte, 48)
	base[0], base[1] = 4<<3|4, 2
	binary.BigEndian.PutUint64(base[24:32], nonce)
	binary.BigEndian.PutUint64(base[32:40], panelNTPTimestamp(t1.Add(240*time.Millisecond)))
	binary.BigEndian.PutUint64(base[40:48], panelNTPTimestamp(t1.Add(260*time.Millisecond)))

	offset, err := parsePanelNTPReply(base, nonce, t1, t4)
	if err != nil || offset < 200*time.Millisecond-time.Nanosecond || offset > 200*time.Millisecond+time.Nanosecond {
		t.Fatalf("offset=%v err=%v", offset, err)
	}
	for _, test := range []struct {
		name   string
		edit   func([]byte)
		length int
		err    error
	}{
		{"truncated packet", nil, 47, errClockNTPReply},
		{"unsynchronized server", func(b []byte) { b[0] |= 3 << 6 }, 48, errClockNTPReply},
		{"wrong version", func(b []byte) { b[0] = 2<<3 | 4 }, 48, errClockNTPReply},
		{"wrong mode", func(b []byte) { b[0] = 4<<3 | 5 }, 48, errClockNTPReply},
		{"unsynchronized stratum", func(b []byte) { b[1] = 16 }, 48, errClockNTPReply},
		{"kiss of death", func(b []byte) { b[1] = 0 }, 48, errClockNTPReply},
		{"wrong origin", func(b []byte) { b[24] ^= 0xff }, 48, errClockNTPReply},
		{"missing receive timestamp", func(b []byte) { clear(b[32:40]) }, 48, errClockNTPReply},
		{"reversed server timestamps", func(b []byte) {
			binary.BigEndian.PutUint64(b[32:40], binary.BigEndian.Uint64(b[40:48])+(1<<20))
		}, 48, errClockNTPReply},
		{"excessive server processing time", func(b []byte) {
			binary.BigEndian.PutUint64(b[40:48], panelNTPTimestamp(t1.Add(time.Second)))
		}, 48, errClockNTPDelay},
		{"excessive root dispersion", func(b []byte) { binary.BigEndian.PutUint32(b[8:12], 10<<16) }, 48, errClockNTPDelay},
		{"excessive clock difference", func(b []byte) {
			binary.BigEndian.PutUint64(b[32:40], panelNTPTimestamp(t1.Add(6*time.Minute)))
			binary.BigEndian.PutUint64(b[40:48], panelNTPTimestamp(t1.Add(6*time.Minute+time.Millisecond)))
		}, 48, errClockNTPDrift},
	} {
		t.Run(test.name, func(t *testing.T) {
			data := append([]byte(nil), base...)
			if test.edit != nil {
				test.edit(data)
			}
			if _, err := parsePanelNTPReply(data[:test.length], nonce, t1, t4); !errors.Is(err, test.err) {
				t.Fatalf("got %v, want %v", err, test.err)
			}
		})
	}
}
