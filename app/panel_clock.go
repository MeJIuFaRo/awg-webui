package main

import (
	"context"
	"crypto/rand"
	"encoding/binary"
	"errors"
	"net"
	"net/netip"
	"path"
	"strings"
	"sync"
	"time"
	_ "time/tzdata"
)

const (
	panelNTPTimeout      = 4 * time.Second
	panelNTPPeerTimeout  = 1200 * time.Millisecond
	panelNTPPollInterval = time.Hour
	panelNTPRetry        = 5 * time.Minute
	panelNTPMaxDrift     = 5 * time.Minute
	panelNTPMaxDelay     = time.Second
	panelNTPMaxDistance  = 3 * time.Second
	panelNTPPacketSize   = 48
	panelNTPEpoch        = 2208988800
)

var (
	errClockZone           = errors.New("Укажите часовой пояс IANA")
	errClockNTPServer      = errors.New("Выберите NTP-сервер из списка")
	errClockNTPDisabled    = errors.New("Синхронизация NTP отключена")
	errClockNTPSuperseded  = errors.New("Настройки NTP изменились во время синхронизации")
	errClockNTPUnavailable = errors.New("Сервер NTP недоступен")
	errClockNTPReply       = errors.New("Сервер NTP вернул некорректный ответ")
	errClockNTPDelay       = errors.New("Ответ NTP недостаточно точен из-за задержки или погрешности сервера")
	errClockNTPDrift       = errors.New("Расхождение времени с сервером NTP превышает 5 минут")
)

type clockSettings struct {
	TimeZone   string `json:"timeZone"`
	NTPEnabled bool   `json:"ntpEnabled"`
	NTPServer  string `json:"ntpServer"`
}

func defaultClockSettings() clockSettings {
	return clockSettings{TimeZone: "UTC", NTPServer: "time.cloudflare.com"}
}

func validateClock(cfg clockSettings) error {
	zone := cfg.TimeZone
	if zone == "" || zone == "Local" || zone == "localtime" || zone == "posixrules" ||
		path.Clean(zone) != zone || strings.ContainsAny(zone, "\\") ||
		strings.HasPrefix(zone, "right/") || strings.HasPrefix(zone, "posix/") {
		return errClockZone
	}
	if _, err := time.LoadLocation(zone); err != nil {
		return errClockZone
	}
	if !allowedPanelNTPServer(cfg.NTPServer) {
		return errClockNTPServer
	}
	return nil
}

func allowedPanelNTPServer(server string) bool {
	switch server {
	case "time.cloudflare.com", "time.google.com", "pool.ntp.org":
		return true
	default:
		return false
	}
}

type panelClock struct {
	mu         sync.Mutex
	settings   clockSettings
	offset     time.Duration
	lastSyncMs int64
	nextPoll   time.Time
	err        error
	attempt    *panelClockAttempt
	wake       chan struct{}
	query      func(context.Context, string) (time.Duration, error)
}

type panelClockAttempt struct {
	done   chan struct{}
	cancel context.CancelFunc
	stale  bool
	err    error
}

func newPanelClock(initial clockSettings) *panelClock {
	if validateClock(initial) != nil {
		initial = defaultClockSettings()
	}
	return &panelClock{
		settings: initial,
		wake:     make(chan struct{}, 1),
		query:    queryPanelNTP,
	}
}

func (c *panelClock) configure(cfg clockSettings) {
	c.mu.Lock()
	defer c.mu.Unlock()
	old := c.settings
	c.settings = cfg
	if cfg.NTPEnabled == old.NTPEnabled && cfg.NTPServer == old.NTPServer {
		return
	}

	c.offset, c.lastSyncMs, c.nextPoll, c.err = 0, 0, time.Time{}, nil
	if c.attempt != nil {
		c.attempt.stale = true
		c.attempt.cancel()
	}
	c.signalPoll()
}

func (c *panelClock) status() object {
	c.mu.Lock()
	defer c.mu.Unlock()
	message := ""
	if c.err != nil {
		message = c.err.Error()
	}
	offsetMs := c.offset.Milliseconds()
	return object{
		"timeZone":   c.settings.TimeZone,
		"ntpEnabled": c.settings.NTPEnabled,
		"ntpServer":  c.settings.NTPServer,
		"nowMs":      time.Now().UnixMilli() + offsetMs,
		"offsetMs":   offsetMs,
		"lastSyncMs": c.lastSyncMs,
		"error":      message,
		"syncing":    c.attempt != nil && !c.attempt.stale,
	}
}

func (c *panelClock) signalPoll() {
	select {
	case c.wake <- struct{}{}:
	default:
	}
}

func (c *panelClock) run(ctx context.Context) {
	timer := time.NewTimer(0)
	defer timer.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-c.wake:
		case <-timer.C:
		}

		c.mu.Lock()
		enabled, nextPoll := c.settings.NTPEnabled, c.nextPoll
		c.mu.Unlock()
		if !enabled {
			timer.Stop()
			continue
		}
		if wait := time.Until(nextPoll); wait > 0 {
			timer.Reset(wait)
			continue
		}
		_ = c.sync(ctx, true)
	}
}

func (c *panelClock) syncNow(ctx context.Context) error {
	return c.sync(ctx, false)
}

func (c *panelClock) sync(ctx context.Context, onlyWhenDue bool) error {
	for {
		if err := ctx.Err(); err != nil {
			return err
		}
		c.mu.Lock()
		if !c.settings.NTPEnabled {
			c.mu.Unlock()
			return errClockNTPDisabled
		}
		if onlyWhenDue && time.Until(c.nextPoll) > 0 {
			// A manual exchange may have updated the schedule while the timer fired.
			c.mu.Unlock()
			return nil
		}
		attempt := c.attempt
		if attempt == nil {
			// A caller may stop waiting without canceling the other callers' exchange.
			request, cancel := context.WithTimeout(context.Background(), panelNTPTimeout)
			attempt = &panelClockAttempt{done: make(chan struct{}), cancel: cancel}
			c.attempt = attempt
			go c.completeSync(request, c.settings.NTPServer, attempt)
		}
		current := !attempt.stale
		c.mu.Unlock()

		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-attempt.done:
		}
		if current {
			return attempt.err
		}
		// If settings changed before this call, wait for the canceled exchange to release its socket.
	}
}

func (c *panelClock) completeSync(ctx context.Context, server string, attempt *panelClockAttempt) {
	defer attempt.cancel()
	offset, err := c.query(ctx, server)
	switch err {
	case nil, errClockNTPReply, errClockNTPDelay, errClockNTPDrift:
	default:
		err = errClockNTPUnavailable
	}

	c.mu.Lock()
	defer c.mu.Unlock()
	if attempt.stale {
		attempt.err = errClockNTPSuperseded
	} else {
		attempt.err, c.err = err, err
		now := time.Now()
		if err == nil {
			c.offset, c.lastSyncMs = offset, now.UnixMilli()
			c.nextPoll = now.Add(panelNTPPollInterval)
		} else {
			c.nextPoll = now.Add(panelNTPRetry)
		}
	}
	c.attempt = nil
	close(attempt.done)
	c.signalPoll()
}

func queryPanelNTP(ctx context.Context, server string) (time.Duration, error) {
	return samplePanelNTP(ctx, server, net.DefaultResolver.LookupNetIP, exchangePanelNTP)
}

func samplePanelNTP(
	ctx context.Context,
	server string,
	resolve func(context.Context, string, string) ([]netip.Addr, error),
	exchange func(context.Context, netip.Addr) (time.Duration, error),
) (time.Duration, error) {
	if !allowedPanelNTPServer(server) {
		return 0, errClockNTPServer
	}
	addrs, err := resolve(ctx, "ip", server+".")
	if err != nil {
		return 0, errClockNTPUnavailable
	}

	result := errClockNTPUnavailable
	tried := make(map[netip.Addr]bool, 3)
	for _, addr := range addrs {
		if ctx.Err() != nil || len(tried) == 3 {
			break
		}
		addr = addr.Unmap()
		if addr.Zone() != "" || !publicEndpoint(addr) || tried[addr] {
			continue
		}
		tried[addr] = true
		request, cancel := context.WithTimeout(ctx, panelNTPPeerTimeout)
		offset, err := exchange(request, addr)
		cancel()
		if err == nil {
			return offset, nil
		}
		if err != errClockNTPUnavailable {
			result = err
		}
	}
	return 0, result
}

func exchangePanelNTP(ctx context.Context, addr netip.Addr) (time.Duration, error) {
	dialer := net.Dialer{}
	conn, err := dialer.DialContext(ctx, "udp", netip.AddrPortFrom(addr, 123).String())
	if err != nil {
		return 0, errClockNTPUnavailable
	}
	defer conn.Close()
	stop := context.AfterFunc(ctx, func() { _ = conn.Close() })
	defer stop()
	deadline, _ := ctx.Deadline()
	if err := conn.SetDeadline(deadline); err != nil {
		return 0, errClockNTPUnavailable
	}

	var request [panelNTPPacketSize]byte
	request[0] = 4<<3 | 3 // NTPv4, client mode.
	// The server echoes the randomized transmit field in the reply's originate
	// field. The actual send time is used only for the local calculation.
	if _, err := rand.Read(request[40:48]); err != nil {
		return 0, errClockNTPUnavailable
	}
	nonce := binary.BigEndian.Uint64(request[40:48])
	t1 := time.Now()
	if _, err := conn.Write(request[:]); err != nil {
		return 0, errClockNTPUnavailable
	}
	var response [panelNTPPacketSize + 1]byte
	n, err := conn.Read(response[:])
	t4 := time.Now()
	if err != nil {
		return 0, errClockNTPUnavailable
	}
	return parsePanelNTPReply(response[:n], nonce, t1, t4)
}

func parsePanelNTPReply(data []byte, nonce uint64, t1, t4 time.Time) (time.Duration, error) {
	if len(data) != panelNTPPacketSize {
		return 0, errClockNTPReply
	}
	mode, version, leap, stratum := data[0]&7, (data[0]>>3)&7, data[0]>>6, data[1]
	if mode != 4 || (version != 3 && version != 4) || leap == 3 || stratum == 0 || stratum > 15 ||
		binary.BigEndian.Uint64(data[24:32]) != nonce {
		return 0, errClockNTPReply
	}
	t2, t3 := binary.BigEndian.Uint64(data[32:40]), binary.BigEndian.Uint64(data[40:48])
	serverElapsed := panelNTPDifference(t3, t2)
	if t2 == 0 || t3 == 0 || serverElapsed < 0 {
		return 0, errClockNTPReply
	}

	elapsed := t4.Sub(t1)
	wallElapsed := t4.Round(0).Sub(t1.Round(0))
	delay := elapsed - serverElapsed
	rootDelay := time.Duration(int32(binary.BigEndian.Uint32(data[4:8]))) * time.Second / (1 << 16)
	rootDispersion := time.Duration(binary.BigEndian.Uint32(data[8:12])) * time.Second / (1 << 16)
	rootDistance := max(0, rootDelay)/2 + rootDispersion + max(0, delay)/2
	if elapsed <= 0 || elapsed > panelNTPTimeout ||
		(wallElapsed-elapsed).Abs() > time.Millisecond ||
		delay < -time.Millisecond || delay > panelNTPMaxDelay || rootDistance > panelNTPMaxDistance {
		return 0, errClockNTPDelay
	}

	// Compute differences on the wire to handle the NTP seconds field rollover.
	fromSend := panelNTPDifference(t2, panelNTPTimestamp(t1))
	fromReceive := panelNTPDifference(t3, panelNTPTimestamp(t4))
	if fromSend.Abs() > panelNTPMaxDrift+panelNTPTimeout || fromReceive.Abs() > panelNTPMaxDrift+panelNTPTimeout {
		return 0, errClockNTPDrift
	}
	offset := (fromSend + fromReceive) / 2
	if offset.Abs() > panelNTPMaxDrift {
		return 0, errClockNTPDrift
	}
	return offset, nil
}

func panelNTPTimestamp(t time.Time) uint64 {
	seconds := uint64(t.Unix() + panelNTPEpoch)
	fraction := (uint64(t.Nanosecond()) << 32) / uint64(time.Second)
	return seconds<<32 | fraction
}

func panelNTPDifference(a, b uint64) time.Duration {
	delta := int64(a - b) // Signed 32.32 seconds.
	seconds, fraction := delta/(1<<32), delta%(1<<32)
	return time.Duration(seconds)*time.Second + time.Duration(fraction)*time.Second/(1<<32)
}
