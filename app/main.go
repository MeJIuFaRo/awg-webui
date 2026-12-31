package main

import (
	"errors"
	"fmt"
	"log"
	"net/http"
	"os"
	"os/exec"
	"os/signal"
	"regexp"
	"runtime"
	"strings"
	"syscall"
	"time"

	"github.com/MeJIuFaRo/awg-webui/loglevel"
	"github.com/MeJIuFaRo/awg-webui/paneladdr"
	"github.com/MeJIuFaRo/awg-webui/portbind"
	"golang.org/x/crypto/argon2"
	"golang.org/x/sys/unix"
)

type credential struct {
	Username   string
	Salt, Hash []byte
}

func passwordHash(password string, salt []byte) []byte {
	return argon2.IDKey([]byte(password), salt, 3, 48*1024, 1, 32)
}
func initializeWeb() error {
	// The panel never mounts the server's VPN identity.
	return initializeAccounts("/auth", "/auth-key", env("WEB_USERNAME", "admin"), os.Getenv("WEB_PASSWORD"))
}

// Docker attaches legacy volumes at these paths before the process starts.
// Fall back only if the mount point is absent, never on a permissions error.
func controlDir(legacy, grouped string) string {
	if _, err := os.Stat(legacy); os.IsNotExist(err) {
		return grouped
	}
	return legacy
}

var portSocket = controlDir("/run/awg-port", "/vol/events_data/port-run") + "/bind.sock"

// Only events uses host networking. Keep service discovery and UDP socket
// allocation here so the network agent needs no host privileges.
func startHostServices() error {
	if err := paneladdr.Discover(); err != nil {
		return err
	}
	port, err := configuredPort()
	if err != nil {
		return err
	}
	go func() {
		if err := portbind.Serve(portSocket, port); err != nil {
			log.Fatal("ERROR UDP socket listener: ", err)
		}
	}()
	return nil
}

func caddy(host, email string, staging bool) (string, error) {
	dir := "https://acme-v02.api.letsencrypt.org/directory"
	if staging {
		dir = "https://acme-staging-v02.api.letsencrypt.org/directory"
	}
	if !validHost(host) {
		return "", errors.New("invalid SERVER_HOST")
	}
	global, profile, contact := "", "", ""
	if publicIPv4(host) {
		global = "default_sni " + host
		profile = "profile shortlived"
	}
	if email != "" {
		if !regexp.MustCompile("^[a-zA-Z0-9._%+-]+@[a-zA-Z0-9.-]+$").MatchString(email) {
			return "", errors.New("invalid ACME_EMAIL")
		}
		contact = "email " + email
	}
	return fmt.Sprintf(`{
 admin off
 auto_https disable_redirects
 %s
 servers {
  protocols h1 h2
 }
}
:80 {
 respond 404
}
https://%s {
 tls {
  issuer acme {
   dir %s
   disable_tlsalpn_challenge
   %s
   %s
  }
 }
 encode zstd gzip
 reverse_proxy web:8080
}
`, global, host, dir, profile, contact), nil
}
func initializeAgent() error {
	host := strings.ToLower(env("SERVER_HOST", ""))
	if host == "" {
		b, _ := os.ReadFile("/proxy/auto-ip")
		host = string(b)
		if !publicIPv4(host) {
			ip, e := detectIP()
			if e != nil {
				return e
			}
			host = ip
			if e = atomicWrite("/proxy/auto-ip", []byte(ip), 0644); e != nil {
				return e
			}
		}
	}
	if _, e := os.Stat("/state/peers.db"); e == nil {
		if _, e = os.Stat("/secret/defaults.json"); e != nil {
			return errors.New("existing database missing identity, restore secrets")
		}
	}
	keys, e := defaultsFile()
	if e != nil {
		return e
	}
	if _, e = loadConfig(host, keys); e != nil {
		return e
	}
	cfg, e := caddy(host, env("ACME_EMAIL", ""), env("ACME_STAGING", "false") == "true")
	if e != nil {
		return e
	}
	if e = atomicWrite("/proxy/host", []byte(host), 0644); e != nil {
		return e
	}
	return atomicWrite("/proxy/Caddyfile", []byte(cfg), 0644)
}

// Docker clears effective capabilities for non-root users. Start the collector
// as UID 10001 with only NET_BIND_SERVICE for an explicitly selected low port
// (including a low port previously saved in the VPN database).
func launchCollector(command string) error {
	cmd := exec.Command("/app", command)
	cmd.Stdout, cmd.Stderr = os.Stdout, os.Stderr
	cmd.SysProcAttr = &syscall.SysProcAttr{
		Credential: &syscall.Credential{Uid: 10001, Gid: 10001},
	}
	if command == "events" {
		cmd.SysProcAttr.AmbientCaps = []uintptr{unix.CAP_NET_BIND_SERVICE}
	}
	signals := make(chan os.Signal, 1)
	signal.Notify(signals, os.Interrupt, syscall.SIGTERM)
	defer signal.Stop(signals)
	if err := cmd.Start(); err != nil {
		return err
	}
	done := make(chan error, 1)
	go func() { done <- cmd.Wait() }()
	select {
	case err := <-done:
		return err
	case sig := <-signals:
		// The launcher has no CAP_KILL. Exiting PID 1 also stops the worker
		// when the kernel disallows forwarding across the UID boundary.
		if err := cmd.Process.Signal(sig); err != nil {
			return nil
		}
		return <-done
	}
}

// The supervisor needs to start the API under its own UID and read the LAN
// discovery volume. Caddy itself only needs the two privileged TCP ports.
func launchCaddy() error {
	runtime.LockOSThread()
	if err := unix.Prctl(unix.PR_SET_NO_NEW_PRIVS, 1, 0, 0, 0); err != nil {
		return err
	}
	header := unix.CapUserHeader{Version: unix.LINUX_CAPABILITY_VERSION_3}
	var caps [2]unix.CapUserData
	caps[0].Effective = 1 << unix.CAP_NET_BIND_SERVICE
	caps[0].Permitted = caps[0].Effective
	if err := unix.Capset(&header, &caps[0]); err != nil {
		return err
	}
	return syscall.Exec("/usr/bin/caddy", []string{"caddy", "run", "--config", "-"},
		[]string{"PATH=/usr/bin:/bin", "XDG_DATA_HOME=/data", "XDG_CONFIG_HOME=/config", "HOME=/tmp"})
}

func run() error {
	if os.Geteuid() == 0 && len(os.Args) == 2 && (os.Args[1] == "events" || os.Args[1] == "check-events") {
		return launchCollector(os.Args[1])
	}
	switch strings.Join(os.Args[1:], " ") {
	case "native-sync":
		return syncFromNativeApp()
	case "agent":
		loglevel.Start()
		if err := initializeAgent(); err != nil {
			return err
		}
		return runVPN()
	case "web", "web-local":
		loglevel.Start()
		return webMain(os.Args[1] == "web-local")
	case "panel":
		return syscall.Exec("/usr/local/bin/awg-edge", []string{"awg-edge", "panel"}, os.Environ())
	case "caddy-run":
		return launchCaddy()
	case "events":
		return eventsMain()
	case "password":
		password, e := bootstrapPassword("/auth", "/auth-key")
		if e != nil {
			return e
		}
		fmt.Println(password)
		return nil
	case "check-agent", "check-dns", "check-web", "check-events":
		path := sockAgent
		if os.Args[1] == "check-dns" {
			path = sockDNS
		}
		if os.Args[1] == "check-events" {
			if err := portbind.Check(portSocket); err != nil {
				return err
			}
			path = eventSocket
		}
		client := unixClient(path)
		url := "http://local/health"
		if os.Args[1] == "check-web" {
			client = &http.Client{}
			url = "http://127.0.0.1:8080/health"
		}
		client.Timeout = 3 * time.Second
		r, e := client.Get(url)
		if e != nil {
			return e
		}
		defer r.Body.Close()
		if r.StatusCode != 200 {
			return errors.New("unhealthy")
		}
		return nil
	default:
		return errors.New("usage: /app agent|panel|web|web-local|events|password|check-{agent,dns,web,events}")
	}
}
func main() {
	if e := run(); e != nil {
		log.Fatal("ERROR ", e)
	}
}
