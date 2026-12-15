package main

import (
	"crypto/ecdh"
	"crypto/rand"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math/big"
	"net/http"
	"net/netip"
	"os"
	"regexp"
	"strconv"
	"strings"
	"time"
)

type object = map[string]any

const sockAgent = "/run/agent/control.sock"
const sockDNS = "/run/dns/control.sock"

type config struct {
	Host, Subnet, DNS, Allowed, Keepalive, Cascade string
	Port, MTU, CascadePort                         int
	Params                                         map[string]string
}

func env(key, fallback string) string {
	if v, ok := os.LookupEnv(key); ok {
		return strings.TrimSpace(v)
	}
	return fallback
}

func randomBytes(n int) []byte {
	b := make([]byte, n)
	if _, err := rand.Read(b); err != nil {
		panic(err)
	}
	return b
}
func token() string { return base64.RawURLEncoding.EncodeToString(randomBytes(24)) }
func keyPair() (string, string) {
	b := randomBytes(32)
	b[0] &= 248
	b[31] &= 127
	b[31] |= 64
	k, err := ecdh.X25519().NewPrivateKey(b)
	if err != nil {
		panic(err)
	}
	return base64.StdEncoding.EncodeToString(b), base64.StdEncoding.EncodeToString(k.PublicKey().Bytes())
}

func publicIPv4(s string) bool {
	a, e := netip.ParseAddr(s)
	if e != nil || !a.Is4() || !a.IsGlobalUnicast() || a.IsPrivate() {
		return false
	}
	for _, prefix := range []string{"0.0.0.0/8", "100.64.0.0/10", "192.0.0.0/24", "192.0.2.0/24", "192.88.99.0/24", "198.18.0.0/15", "198.51.100.0/24", "203.0.113.0/24", "240.0.0.0/4"} {
		if netip.MustParsePrefix(prefix).Contains(a) {
			return false
		}
	}
	return true
}

var label = regexp.MustCompile("^[a-z0-9]([a-z0-9-]{0,61}[a-z0-9])?$")

// Only the client consumes I1-I5. Reject malformed tags before export,
// since a successful server-side syncconf cannot validate client options.
var specialTags = regexp.MustCompile(`^(<(b[ \t]+(0x)?([a-fA-F0-9]{2})+|(r|rd|rc|dz)[ \t]+[0-9]{1,4}|t|d|ds)>[ \t]*)+$`)

func validHost(s string) bool {
	if publicIPv4(s) {
		return true
	}
	if len(s) > 253 || !strings.Contains(s, ".") {
		return false
	}
	for _, l := range strings.Split(s, ".") {
		if !label.MatchString(l) {
			return false
		}
	}
	return strings.ContainsAny(s[strings.LastIndexByte(s, '.')+1:], "abcdefghijklmnopqrstuvwxyz")
}

func detectIP() (string, error) {
	client := http.Client{Timeout: 7 * time.Second}
	votes := map[string]int{}
	for _, url := range []string{"https://api.ipify.org", "https://ipv4.icanhazip.com", "https://checkip.amazonaws.com"} {
		resp, err := client.Get(url)
		if err != nil {
			continue
		}
		data, err := io.ReadAll(io.LimitReader(resp.Body, 65))
		resp.Body.Close()
		ip := strings.TrimSpace(string(data))
		if err == nil && resp.StatusCode == 200 && publicIPv4(ip) {
			votes[ip]++
			if votes[ip] >= 2 {
				return ip, nil
			}
		}
	}
	return "", errors.New("cannot establish public IPv4 from two independent services, set SERVER_HOST")
}

func atomicWrite(file string, data []byte, mode os.FileMode) error {
	tmp := file + ".new"
	f, err := os.OpenFile(tmp, os.O_CREATE|os.O_TRUNC|os.O_WRONLY, mode)
	if err != nil {
		return err
	}
	defer os.Remove(tmp)
	if _, err = f.Write(data); err == nil {
		err = f.Sync()
	}
	if e := f.Close(); err == nil {
		err = e
	}
	if err != nil {
		return err
	}
	return os.Rename(tmp, file)
}

func numeric(env func(string, string) string, key string, d, lo, hi int) (int, error) {
	i, err := strconv.Atoi(env(key, strconv.Itoa(d)))
	if err != nil || i < lo || i > hi {
		return 0, fmt.Errorf("%s must be between %d and %d", key, lo, hi)
	}
	return i, nil
}

func interval(s string, max uint64) (lo, hi uint64, ok bool) {
	x, y, has := strings.Cut(s, "-")
	if !has {
		y = x
	}
	a, e := strconv.ParseUint(x, 10, 32)
	b, f := strconv.ParseUint(y, 10, 32)
	return a, b, e == nil && f == nil && a <= b && b <= max
}

type field struct{ key, name, def string }

var common = []field{
	{"JC", "Jc", ""}, {"JMIN", "Jmin", "10"}, {"JMAX", "Jmax", "50"},
	{"S1", "S1", "12"}, {"S2", "S2", "12"}, {"S3", "S3", "12"}, {"S4", "S4", "12"},
	{"H1", "H1", "1"}, {"H2", "H2", "2"}, {"H3", "H3", "3"}, {"H4", "H4", "4"},
	{"CONTENT_PADDING_ADDITION", "ContentPaddingAddition", ""}, {"REKEY_AFTER_TIME", "RekeyAfterTime", "100-120"},
	{"REKEY_TIMEOUT", "RekeyTimeout", "3-7"}, {"REJECT_AFTER_TIME", "RejectAfterTime", "150-180"},
	{"KEEPALIVE_TIMEOUT", "KeepaliveTimeout", "5-15"}, {"MAX_HANDSHAKE_ATTEMPTS", "MaxHandshakeAttempts", "15-20"},
	{"RANDOM_TRAILERS", "RandomTrailers", "on"}, {"DISABLE_COOKIES", "DisableCookies", "on"},
}

func configuredPort() (int, error) {
	if env("AWG_PORT", "") == "" {
		return 0, nil
	}
	port, err := numeric(env, "AWG_PORT", 0, 1, 65535)
	if port == 1053 {
		return 0, errors.New("port 1053 is reserved for DNS")
	}
	return port, err
}

func loadConfig(host string, defaults map[string]string) (config, error) {
	return parseConfig(host, defaults, func(key, fallback string) string {
		if key == "AWG_PORT" && env(key, "") == "" {
			// Before the agent opens its store, only validate the other fields.
			return fallback
		}
		return env(key, fallback)
	})
}

// Configuration from an archive is subject to the same constraints as .env.
// Never modify the process environment while validating an upload.
func parseConfig(host string, defaults map[string]string, env func(string, string) string) (config, error) {
	c := config{Host: host, Subnet: env("AWG_SUBNET", "10.8.1.0/24"), DNS: env("AWG_DNS", "172.29.172.254"), Allowed: env("AWG_ALLOWED_IPS", "0.0.0.0/0,::/0"), Keepalive: env("AWG_PERSISTENT_KEEPALIVE", "25-35"), Cascade: strings.ToLower(env("AWG_CASCADE_ENDPOINT", "")), Params: map[string]string{}}
	var e error
	if !validHost(host) || (c.Cascade != "" && !validHost(c.Cascade)) {
		return c, errors.New("invalid public endpoint")
	}
	if c.Port, e = numeric(env, "AWG_PORT", legacyVPNPort, 1, 65535); e != nil {
		return c, e
	}
	if c.Port == 1053 {
		return c, errors.New("port 1053 is reserved for DNS")
	}
	if c.MTU, e = numeric(env, "AWG_MTU", 1280, 576, 9000); e != nil {
		return c, e
	}
	if env("AWG_CASCADE_PORT", "") != "" {
		if c.CascadePort, e = numeric(env, "AWG_CASCADE_PORT", 0, 1, 65535); e != nil {
			return c, e
		}
	}
	p, e := netip.ParsePrefix(c.Subnet)
	if e != nil || !p.Addr().Is4() || !p.Addr().IsPrivate() || p != p.Masked() || p.Bits() < 16 || p.Bits() > 30 || p.Overlaps(netip.MustParsePrefix("172.29.172.0/24")) {
		return c, errors.New("AWG_SUBNET must be a non-overlapping private IPv4 network /16 to /30")
	}
	dns, e := netip.ParseAddr(c.DNS)
	if e != nil || !dns.Is4() || dns.As4()[3] < 2 || dns.As4()[3] > 254 || !netip.MustParsePrefix("172.29.172.0/24").Contains(dns) {
		return c, errors.New("AWG_DNS must be in 172.29.172.2-254")
	}
	allowed := strings.Split(c.Allowed, ",")
	for i, v := range allowed {
		allowed[i] = strings.TrimSpace(v)
		if _, e := netip.ParsePrefix(allowed[i]); e != nil {
			return c, errors.New("invalid AWG_ALLOWED_IPS")
		}
	}
	c.Allowed = strings.Join(allowed, ",")
	if _, _, ok := interval(c.Keepalive, 65535); !ok {
		return c, errors.New("invalid AWG_PERSISTENT_KEEPALIVE")
	}
	for _, f := range common {
		v := env("AWG_"+f.key, f.def)
		if f.key == "JC" && v == "" {
			v = defaults["Jc"]
		}
		if f.def == "on" {
			if v == "off" || v == "" {
				continue
			}
			if v != "on" {
				return c, fmt.Errorf("AWG_%s must be on/off", f.key)
			}
		} else if v != "" {
			lo, hi, ok := interval(v, 0xffffffff)
			if strings.HasPrefix(f.name, "J") || strings.HasPrefix(f.name, "S") {
				ok = ok && lo == hi && hi <= 65535
			}
			if !ok {
				return c, fmt.Errorf("invalid AWG_%s", f.key)
			}
		}
		if v != "" {
			c.Params[f.name] = v
		}
	}
	if min, _, _ := interval(c.Params["Jmin"], 65535); min > 0 {
		if max, _, ok := interval(c.Params["Jmax"], 65535); ok && min > max {
			return c, errors.New("Jmin exceeds Jmax")
		}
	}
	sizes := map[int]bool{}
	for i, base := range []int{148, 92, 64, 32} {
		n, _ := strconv.Atoi(c.Params[fmt.Sprintf("S%d", i+1)])
		if sizes[base+n] {
			return c, errors.New("S1-S4 create equal packet sizes")
		}
		sizes[base+n] = true
		a, b, ok := interval(c.Params[fmt.Sprintf("H%d", i+1)], 0xffffffff)
		if ok {
			for j := 1; j <= i; j++ {
				x, y, valid := interval(c.Params[fmt.Sprintf("H%d", j)], 0xffffffff)
				if valid && a <= y && x <= b {
					return c, errors.New("overlapping H1-H4")
				}
			}
		}
	}
	for i := 1; i <= 5; i++ {
		k := "I" + strconv.Itoa(i)
		v := env("AWG_"+k, "")
		if len(v) > 4096 || (v != "" && !specialTags.MatchString(v)) {
			return c, fmt.Errorf("invalid %s", k)
		}
		if v != "" {
			c.Params[k] = v
		}
	}
	switch env("AWG_HEADER_PROTECTION", "on") {
	case "on":
		c.Params["HeaderProtectionKey"] = defaults["HeaderProtectionKey"]
	case "off":
	default:
		return c, errors.New("AWG_HEADER_PROTECTION must be on/off")
	}
	return c, nil
}

func defaultsFile() (map[string]string, error) {
	return defaultsAt("/secret/defaults.json")
}

func defaultsAt(path string) (map[string]string, error) {
	b, e := os.ReadFile(path)
	if os.IsNotExist(e) {
		priv, pub := keyPair()
		h, _ := keyPair()
		n, e := rand.Int(rand.Reader, big.NewInt(3))
		if e != nil {
			return nil, e
		}
		d := map[string]string{"Jc": strconv.Itoa(4 + int(n.Int64())), "HeaderProtectionKey": h, "private": priv, "public": pub}
		b, _ = json.Marshal(d)
		return d, atomicWrite(path, b, 0600)
	}
	if e != nil {
		return nil, e
	}
	var d map[string]string
	// Older installations may still need master to migrate their clients.
	// Do not rewrite an existing identity file during startup.
	if json.Unmarshal(b, &d) != nil || d["private"] == "" || d["public"] == "" || d["HeaderProtectionKey"] == "" || d["Jc"] == "" {
		return nil, errors.New("corrupt identity store")
	}
	return d, nil
}
