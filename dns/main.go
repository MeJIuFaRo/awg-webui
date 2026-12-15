package main

import (
	"context"
	"errors"
	"fmt"
	"log"
	"net"
	"net/http"
	"os"
	"os/signal"
	"path/filepath"
	"strconv"
	"syscall"
	"time"
	_ "time/tzdata"

	"github.com/miekg/dns"
)

const controlPath = "/run/dns/control.sock"

func env(name, fallback string) string {
	if s := os.Getenv(name); s != "" {
		return s
	}
	return fallback
}

func listenControl(path string) (net.Listener, error) {
	if err := os.MkdirAll(filepath.Dir(path), 0750); err != nil {
		return nil, err
	}
	if fi, err := os.Lstat(path); err == nil {
		if fi.Mode()&os.ModeSocket == 0 {
			return nil, errors.New("путь сокета занят файлом")
		}
		if err := os.Remove(path); err != nil {
			return nil, err
		}
	} else if !os.IsNotExist(err) {
		return nil, err
	}
	ln, err := net.Listen("unix", path)
	if err != nil {
		return nil, err
	}
	if err := os.Chown(path, -1, 10001); err != nil {
		ln.Close()
		return nil, err
	}
	if err := os.Chmod(path, 0660); err != nil {
		ln.Close()
		return nil, err
	}
	return ln, nil
}

func run(ctx context.Context) error {
	zone, err := time.LoadLocation(env("TZ", "Europe/Moscow"))
	if err != nil {
		return err
	}
	enabled, err := strconv.ParseBool(env("DNS_FILTER_ENABLED", "false"))
	if err != nil {
		return fmt.Errorf("DNS_FILTER_ENABLED: %w", err)
	}
	auto, err := strconv.ParseBool(env("DNS_AUTO_UPDATE", "true"))
	if err != nil {
		return fmt.Errorf("DNS_AUTO_UPDATE: %w", err)
	}
	s, err := openService("/dnsdata", env("AWG_DNS", "172.29.172.254"), config{
		Enabled: enabled, AutoUpdate: auto, UpdateTime: env("DNS_UPDATE_TIME", "04:30"),
		Lists: defaults(), Rules: []rule{},
	})
	if err != nil {
		return err
	}
	// The AWG redirect and ingress restrictions are IPv4-only.
	udp, err := net.ListenPacket("udp4", ":1053")
	if err != nil {
		return err
	}
	defer udp.Close()
	tcp, err := net.Listen("tcp4", ":1053")
	if err != nil {
		return err
	}
	defer tcp.Close()
	socket, err := listenControl(controlPath)
	if err != nil {
		return err
	}
	defer socket.Close()
	api := &http.Server{
		Handler: s.control(), ReadHeaderTimeout: 5 * time.Second, ReadTimeout: 30 * time.Second,
		WriteTimeout: 90 * time.Second, IdleTimeout: 30 * time.Second, MaxHeaderBytes: 32 << 10,
	}
	datagrams := &dns.Server{PacketConn: udp, Handler: s, UDPSize: 4096}
	streams := &dns.Server{Listener: tcp, Handler: s}
	failures := make(chan error, 3)
	go func() { failures <- datagrams.ActivateAndServe() }()
	go func() { failures <- streams.ActivateAndServe() }()
	go func() { failures <- api.Serve(socket) }()
	go s.schedule(ctx, zone)
	select {
	case err := <-failures:
		return err
	case <-ctx.Done():
		shutdown, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		_ = api.Shutdown(shutdown)
		_ = datagrams.ShutdownContext(shutdown)
		_ = streams.ShutdownContext(shutdown)
		return nil
	}
}

func healthCheck(path string) error {
	dialer := &net.Dialer{Timeout: 2 * time.Second}
	client := &http.Client{
		Timeout: 3 * time.Second,
		Transport: &http.Transport{
			DisableKeepAlives: true,
			DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
				return dialer.DialContext(ctx, "unix", path)
			},
		},
	}
	resp, err := client.Get("http://local/health")
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("DNS API: HTTP %d", resp.StatusCode)
	}
	return nil
}

func main() {
	if len(os.Args) > 1 {
		if len(os.Args) != 2 || os.Args[1] != "check" {
			log.Fatal("ERROR usage: /dnsd [check]")
		}
		if err := healthCheck(controlPath); err != nil {
			log.Fatal("ERROR ", err)
		}
		return
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	if err := run(ctx); err != nil {
		log.Fatal("ERROR ", err)
	}
}
