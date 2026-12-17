package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"os"
	"os/exec"
	"strconv"
	"syscall"
	"time"

	"github.com/MeJIuFaRo/awg-webui/loglevel"
)

const dnsUser = 10002

func awgProcess(port int) *exec.Cmd {
	cmd := exec.Command("amneziawg-go", "-f", "awg0")
	// Only the aggregate logger writes to fd 3. Keep arbitrary daemon
	// stdout/stderr disconnected. The UDP sockets arrive later via SCM_RIGHTS.
	cmd.ExtraFiles = []*os.File{os.Stderr}
	cmd.Env = append(os.Environ(), "AWG_LOG_FD=3", "AWG_INITIAL_PORT="+strconv.Itoa(port))
	return cmd
}

// Keep the filter on the tunnel's network stack: it must see the client IP
// before NAT. The separate Unbound container remains its upstream.
func dnsProcess() *exec.Cmd {
	cmd := exec.Command("/dnsd")
	cmd.Stdout, cmd.Stderr = os.Stdout, os.Stderr
	cmd.SysProcAttr = &syscall.SysProcAttr{
		Credential: &syscall.Credential{Uid: dnsUser, Gid: dnsUser},
		Pdeathsig:  syscall.SIGTERM,
	}
	cmd.Env = []string{"GOMAXPROCS=1", "GOMEMLIMIT=200MiB"}
	for _, key := range []string{"TZ", "AWG_DNS", "DNS_FILTER_ENABLED", "DNS_AUTO_UPDATE", "DNS_UPDATE_TIME"} {
		if val, ok := os.LookupEnv(key); ok {
			cmd.Env = append(cmd.Env, key+"="+val)
		}
	}
	return cmd
}

func dnsReady(parent context.Context) bool {
	ctx, cancel := context.WithTimeout(parent, 2*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, "http://dns/health", nil)
	if err != nil {
		return false
	}
	res, err := dnsClient.Do(req)
	if err != nil {
		return false
	}
	res.Body.Close()
	return res.StatusCode == http.StatusOK
}

func reportDNS() {
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, "http://dns/counters", nil)
	if err != nil {
		return
	}
	resp, err := dnsClient.Do(req)
	if err != nil {
		loglevel.Debugf("DNS filter counters unavailable")
		return
	}
	defer resp.Body.Close()
	var stats struct{ Queries, Blocked uint64 }
	if resp.StatusCode == http.StatusOK && json.NewDecoder(resp.Body).Decode(&stats) == nil {
		loglevel.Debugf("DNS filter queries=%d blocked=%d", stats.Queries, stats.Blocked)
	}
}

func runVPN() error {
	// The panel has group access to the DNS socket only. DNS runs without
	// supplementary groups or access to the private keys and control API.
	for _, path := range []string{"/dnsdata", "/run/dns"} {
		if err := os.Chown(path, dnsUser, dnsUser); err != nil {
			return err
		}
	}
	dns := dnsProcess()
	if err := dns.Start(); err != nil {
		return fmt.Errorf("start DNS: %w", err)
	}
	loglevel.Diagnostics(reportDNS)
	stopped := make(chan error, 1)
	go func() { stopped <- dns.Wait() }()
	agent := make(chan error, 1)
	go func() { agent <- agentMain() }()
	select {
	case err := <-stopped:
		if err == nil {
			return errors.New("DNS stopped unexpectedly")
		}
		return fmt.Errorf("DNS stopped: %w", err)
	case err := <-agent:
		// Different UIDs and no CAP_KILL: on EPERM let PID 1 exit so
		// Docker can restart the entire service, including the filter.
		if signalErr := dns.Process.Signal(syscall.SIGTERM); signalErr != nil {
			return err
		}
		select {
		case <-stopped:
		case <-time.After(5 * time.Second):
			_ = dns.Process.Kill()
		}
		return err
	}
}
