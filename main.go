package main

import (
	"crypto/subtle"
	"encoding/json"
	"errors"
	"fmt"
	"golang.org/x/crypto/argon2"
	"log"
	"net/http"
	"os"
	"regexp"
	"strings"
	"time"
)

type credential struct {
	Username   string
	Salt, Hash []byte
}

func passwordHash(password string, salt []byte) []byte {
	return argon2.IDKey([]byte(password), salt, 3, 48*1024, 1, 32)
}
func initAuth() error {
	path := "/auth/admin.json"
	user := env("WEB_USERNAME", "admin")
	pw := os.Getenv("WEB_PASSWORD")
	if !validName(user) {
		return errors.New("invalid WEB_USERNAME")
	}
	if b, e := os.ReadFile(path); e == nil {
		var existing credential
		if e = json.Unmarshal(b, &existing); e != nil {
			return e
		}
		if pw == "" && existing.Username != user {
			existing.Username = user
			raw, _ := json.Marshal(existing)
			if e := atomicWrite(path, raw, 0600); e != nil {
				return e
			}
			return os.Chown(path, 10001, 10001)
		}
		if pw == "" || (existing.Username == user && subtle.ConstantTimeCompare(passwordHash(pw, existing.Salt), existing.Hash) == 1) {
			return nil
		}
	} else if !os.IsNotExist(e) {
		return e
	}
	if pw == "" {
		pw = token()
		if e := atomicWrite("/auth/bootstrap", []byte(pw), 0600); e != nil {
			return e
		}
	} else {
		if len(pw) < 14 {
			return errors.New("WEB_PASSWORD must be at least 14 bytes")
		}
		os.Remove("/auth/bootstrap")
	}
	c := credential{Username: user, Salt: randomBytes(16)}
	c.Hash = passwordHash(pw, c.Salt)
	raw, _ := json.Marshal(c)
	if e := atomicWrite(path, raw, 0600); e != nil {
		return e
	}
	return os.Chown(path, 10001, 10001)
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
func initialize() error {
	if _, err := os.Stat("/auth/bootstrap"); err == nil {
		if e := os.Chown("/auth/bootstrap", 0, 0); e != nil {
			return e
		}
	}
	for _, path := range []string{"/auth", "/dnsdata", "/run/dns", "/run/agent"} {
		if e := os.Chown(path, 10001, 10001); e != nil {
			return e
		}
		if e := os.Chmod(path, 0750); e != nil {
			return e
		}
	}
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
	if e = initAuth(); e != nil {
		return e
	}
	if e = atomicWrite("/proxy/host", []byte(host), 0644); e != nil {
		return e
	}
	return atomicWrite("/proxy/Caddyfile", []byte(cfg), 0644)
}

func run() error {
	switch strings.Join(os.Args[1:], " ") {
	case "agent":
		return agentMain()
	case "web":
		return webMain()
	case "init":
		return initialize()
	case "password":
		b, e := os.ReadFile("/auth/bootstrap")
		if e != nil {
			return errors.New("bootstrap password unavailable. Set WEB_PASSWORD in .env to change the password")
		}
		fmt.Println(string(b))
		return nil
	case "check-agent", "check-dns", "check-web":
		path := sockAgent
		if os.Args[1] == "check-dns" {
			path = sockDNS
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
		return errors.New("usage: /app init|agent|web|password|check-{agent,dns,web}")
	}
}
func main() {
	if e := run(); e != nil {
		log.Fatal(e)
	}
}
