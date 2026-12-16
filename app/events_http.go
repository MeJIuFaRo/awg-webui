package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"maps"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"time"
)

const eventSocket = "/run/events/api.sock"
const trafficRoute = "GET /api/v1/traffic"

var eventRoutes = []string{
	"GET /api/v1/events", "GET /api/v1/settings/logging", "PUT /api/v1/settings/logging",
	"GET /api/v1/time", "PUT /api/v1/time", "POST /api/v1/time/sync",
	trafficRoute,
}

func (j *journal) saveLocked(cfg journalConfig) error {
	data, err := json.Marshal(cfg)
	if err != nil {
		return err
	}
	if err = atomicWrite(filepath.Join(j.dir, "settings.json"), data, 0600); err != nil {
		return err
	}
	j.config = cfg
	j.clock.configure(j.effective(cfg.Clock))
	return nil
}

func (j *journal) clockStatus(id string) object {
	j.mu.Lock()
	defer j.mu.Unlock()
	result := j.clock.status()
	result["defaultTimeZone"] = j.zone
	zone := j.config.Zones[id]
	result["useDefaultTimeZone"] = zone == ""
	if zone != "" {
		result["timeZone"] = zone
	}
	return result
}

func (j *journal) loggingHandler(w http.ResponseWriter, r *http.Request) {
	var options loggingSettings
	if r.Method == "PUT" && !decode(w, r, &options) {
		return
	}
	if r.Method == "PUT" && !options.valid() {
		failure(w, 400, "Укажите уровни, размер от 1 до 100 МБ и период от 1 до 168 часов")
		return
	}
	j.mu.Lock()
	defer j.mu.Unlock()
	if r.Method == "PUT" {
		cfg := j.config
		cfg.Logging = options
		if err := j.saveLocked(cfg); err != nil {
			failure(w, 500, "Не удалось сохранить настройки журнала")
			return
		}
	}
	respond(w, 200, j.config.Logging)
}

func (j *journal) timeHandler(w http.ResponseWriter, r *http.Request) {
	id, role := r.Header.Get("X-Panel-Account"), r.Header.Get("X-Panel-Role")
	if id == "" || (role != administrator && role != moderator) || (r.Method == "POST" && role != administrator) {
		failure(w, 403, "Недостаточно прав")
		return
	}
	if r.Method == "PUT" {
		var options struct {
			Zone    *string `json:"timeZone"`
			Enabled *bool   `json:"ntpEnabled"`
			Server  *string `json:"ntpServer"`
		}
		if !decode(w, r, &options) {
			return
		}
		if options.Zone == nil {
			failure(w, 400, "Проверьте параметры времени")
			return
		}
		if role != administrator && (options.Enabled != nil || options.Server != nil) {
			failure(w, 403, "Только администратор может настроить NTP")
			return
		}
		j.mu.Lock()
		cfg := j.config
		if options.Enabled != nil {
			cfg.Clock.NTPEnabled = *options.Enabled
		}
		if options.Server != nil {
			cfg.Clock.NTPServer = *options.Server
		}
		check := cfg.Clock
		check.TimeZone = *options.Zone
		if err := validateClock(j.effective(check)); err != nil {
			j.mu.Unlock()
			failure(w, 400, err.Error())
			return
		}
		cfg.Zones = maps.Clone(cfg.Zones)
		if cfg.Zones == nil {
			cfg.Zones = make(map[string]string)
		}
		if *options.Zone == "" {
			delete(cfg.Zones, id)
		} else {
			cfg.Zones[id] = *options.Zone
		}
		err := j.saveLocked(cfg)
		j.mu.Unlock()
		if err != nil {
			failure(w, 500, "Не удалось сохранить настройки времени")
			return
		}
	}
	if r.Method == "POST" {
		if err := j.clock.syncNow(r.Context()); errors.Is(err, errClockNTPDisabled) {
			failure(w, 400, err.Error())
			return
		}
		// Report synchronization failures in the same status as background errors.
	}
	state := j.clockStatus(id)
	if role != administrator {
		for _, k := range []string{"ntpEnabled", "ntpServer", "lastSyncMs", "error", "syncing"} {
			delete(state, k)
		}
	}
	respond(w, 200, state)
}

func (j *journal) handler() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /health", func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(200) })
	mux.HandleFunc(trafficRoute, j.traffic.handle)
	mux.HandleFunc("GET /api/v1/events", func(w http.ResponseWriter, r *http.Request) {
		q, err := queryEvents(r.URL.Query())
		if err != nil {
			failure(w, 400, "Проверьте параметры страницы журнала")
			return
		}
		ctx, cancel := context.WithTimeout(r.Context(), 10*time.Second)
		defer cancel()
		page, err := j.page(ctx, q)
		if err != nil {
			failure(w, 503, "Не удалось прочитать журнал")
			return
		}
		respond(w, 200, page)
	})
	mux.HandleFunc("GET /api/v1/settings/logging", j.loggingHandler)
	mux.HandleFunc("PUT /api/v1/settings/logging", j.loggingHandler)
	mux.HandleFunc("GET /api/v1/time", j.timeHandler)
	mux.HandleFunc("PUT /api/v1/time", j.timeHandler)
	mux.HandleFunc("POST /api/v1/time/sync", j.timeHandler)
	return mux
}

func (j *journal) listen(conn net.PacketConn) error {
	buf := make([]byte, 65536)
	for {
		n, _, err := conn.ReadFrom(buf)
		if err != nil {
			return err
		}
		now := time.Now()
		e, ok := parseEvent(buf[:n], now)
		if !ok {
			continue
		}
		if err := j.write(e, now); err != nil {
			return fmt.Errorf("event log write: %w", err)
		}
	}
}

func eventsMain() error {
	j, err := openJournal("/events", os.Getenv("TZ"))
	if err != nil {
		return err
	}
	packets, err := net.ListenPacket("udp4", net.JoinHostPort("127.0.0.1", env("EVENTS_PORT", "15514")))
	if err != nil {
		return err
	}
	defer packets.Close()
	if err := os.Remove(eventSocket); err != nil && !os.IsNotExist(err) {
		return err
	}
	listener, err := net.Listen("unix", eventSocket)
	if err != nil {
		return err
	}
	defer listener.Close()
	if err := os.Chmod(eventSocket, 0600); err != nil {
		return err
	}
	if err := startHostServices(); err != nil {
		return err
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go j.clock.run(ctx)
	j.traffic.path = "/traffic/history.db"
	go j.traffic.collect(ctx, unixClient(metricsSocket), restoreStateDir)
	srv := &http.Server{Handler: j.handler(), ReadHeaderTimeout: 3 * time.Second, ReadTimeout: 8 * time.Second, WriteTimeout: 12 * time.Second, IdleTimeout: 30 * time.Second, MaxHeaderBytes: 16384}
	done := make(chan error, 2)
	go func() { done <- j.listen(packets) }()
	go func() { done <- srv.Serve(listener) }()
	log.Print("INFO Приём событий запущен")
	return <-done
}
