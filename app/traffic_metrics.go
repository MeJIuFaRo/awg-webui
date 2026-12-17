package main

import (
	"errors"
	"io"
	"log"
	"net"
	"net/http"
	"os"
	"strconv"
	"strings"
	"time"
)

const metricsSocket = "/run/metrics/stats.sock"
const metricsPath = "/snapshot"

type metricsClient struct {
	ID      string `json:"id"`
	Enabled bool   `json:"enabled"`
	RX      uint64 `json:"rx"`
	TX      uint64 `json:"tx"`
}

type metricsSnapshot struct {
	Healthy bool            `json:"healthy"`
	Uptime  int64           `json:"uptime"`
	Clients []metricsClient `json:"clients"`
}

func serveMetrics(a *agent) (io.Closer, error) {
	if err := os.Remove(metricsSocket); err != nil && !errors.Is(err, os.ErrNotExist) {
		return nil, err
	}
	listener, err := net.Listen("unix", metricsSocket)
	if err != nil {
		return nil, err
	}
	if err = os.Chown(metricsSocket, 0, 10001); err == nil {
		err = os.Chmod(metricsSocket, 0660)
	}
	if err != nil {
		listener.Close()
		return nil, err
	}
	started := a.started
	mux := http.NewServeMux()
	mux.HandleFunc("GET "+metricsPath, func(w http.ResponseWriter, r *http.Request) {
		a.serveTrafficSnapshot(w, r, started, func(field string) (string, error) {
			return timedCommand(1500*time.Millisecond, "awg", "show", "awg0", field)
		})
	})
	server := &http.Server{Handler: mux, ReadHeaderTimeout: 3 * time.Second, WriteTimeout: 4 * time.Second, IdleTimeout: 15 * time.Second, MaxHeaderBytes: 8192}
	go func() {
		if err := server.Serve(listener); !errors.Is(err, http.ErrServerClosed) {
			log.Print("ERROR AWG traffic metrics listener stopped unexpectedly")
		}
	}()
	return server, nil
}

func (a *agent) serveTrafficSnapshot(w http.ResponseWriter, r *http.Request, started time.Time, show func(string) (string, error)) {
	if !a.mu.TryLock() {
		w.WriteHeader(http.StatusServiceUnavailable)
		return
	}
	defer a.mu.Unlock()
	snapshot, err := a.readTrafficSnapshot(r, started, show)
	if err != nil {
		w.WriteHeader(http.StatusServiceUnavailable)
		return
	}
	respond(w, http.StatusOK, snapshot)
}

func (a *agent) readTrafficSnapshot(r *http.Request, started time.Time, show func(string) (string, error)) (metricsSnapshot, error) {
	rows, err := a.s.db.QueryContext(r.Context(), "SELECT id,enabled,public_key FROM clients ORDER BY rowid")
	if err != nil {
		return metricsSnapshot{}, err
	}
	defer rows.Close()
	clients := []metricsClient{}
	active := map[string]int{}
	for rows.Next() {
		var client metricsClient
		var public string
		if err := rows.Scan(&client.ID, &client.Enabled, &public); err != nil {
			return metricsSnapshot{}, err
		}
		if client.Enabled {
			active[public] = len(clients)
		}
		clients = append(clients, client)
	}
	if err := rows.Err(); err != nil {
		return metricsSnapshot{}, err
	}
	transfers, err := show("transfer")
	if err != nil {
		return metricsSnapshot{}, err
	}
	for line := range strings.SplitSeq(transfers, "\n") {
		fields := strings.Fields(line)
		if len(fields) == 0 {
			continue
		}
		if len(fields) != 3 {
			return metricsSnapshot{}, errors.New("malformed AWG transfer counters")
		}
		i, ok := active[fields[0]]
		if !ok {
			return metricsSnapshot{}, errors.New("unexpected peer in AWG transfer counters")
		}
		rx, rxErr := strconv.ParseUint(fields[1], 10, 64)
		tx, txErr := strconv.ParseUint(fields[2], 10, 64)
		if rxErr != nil || txErr != nil {
			return metricsSnapshot{}, errors.New("invalid AWG transfer counters")
		}
		clients[i].RX, clients[i].TX = rx, tx
		delete(active, fields[0])
	}
	if len(active) != 0 {
		return metricsSnapshot{}, errors.New("incomplete AWG transfer counters")
	}
	return metricsSnapshot{Healthy: true, Uptime: int64(time.Since(started).Seconds()), Clients: clients}, nil
}
