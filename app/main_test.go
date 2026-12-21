package main

import (
	"bytes"
	"compress/zlib"
	"encoding/base64"
	"encoding/binary"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestControlDirKeepsExistingLegacyMount(t *testing.T) {
	legacy, grouped := t.TempDir(), t.TempDir()
	if got := controlDir(legacy, grouped); got != legacy {
		t.Errorf("existing mount: got %q, want %q", got, legacy)
	}
	if got := controlDir(filepath.Join(legacy, "missing"), grouped); got != grouped {
		t.Errorf("grouped layout: got %q, want %q", got, grouped)
	}
}

func fixture(t *testing.T) config {
	t.Helper()
	secret, _ := keyPair()
	cfg, e := loadConfig("vpn.example.com", map[string]string{"Jc": "5", "HeaderProtectionKey": secret})
	if e != nil {
		t.Fatal(e)
	}
	return cfg
}
func TestValidate(t *testing.T) {
	for _, s := range []string{"<r 2", "<b 0xabc>", "<foo>", "<r -1>", "<t>\nDNS = 1.1.1.1"} {
		if specialTags.MatchString(s) {
			t.Errorf("accepted malformed packet %q", s)
		}
	}
	if !specialTags.MatchString("<r 2><b 0x0011><t>") {
		t.Fatal("valid client packet rejected")
	}
	t.Run("reserved DNS port", func(t *testing.T) {
		t.Setenv("AWG_PORT", "1053")
		if _, err := loadConfig("vpn.example.com", nil); err == nil {
			t.Fatal("port conflict accepted")
		}
	})
	for _, s := range []string{"127.0.0.1", "169.254.169.254", "10.0.0.1", "203.0.113.1", "100.65.1.1", "evil.org\n:80", "bad.", "abc:443"} {
		if validHost(s) {
			t.Errorf("accepted %q", s)
		}
	}
	for _, s := range []string{"8.8.8.8", "vpn.example.org"} {
		if !validHost(s) {
			t.Error("valid host rejected")
		}
	}
	for k, v := range map[string]string{"AWG_JMIN": "60", "AWG_PORT": "65536", "AWG_S2": "68", "AWG_H1": "2-8", "AWG_SUBNET": "172.29.172.0/24", "AWG_I4": "hello\nPostUp=abc", "AWG_DNS": "127.0.0.1", "AWG_ALLOWED_IPS": "example"} {
		t.Run(k, func(t *testing.T) {
			t.Setenv(k, v)
			if _, e := loadConfig("vpn.example.com", map[string]string{"Jc": "4"}); e == nil {
				t.Error("expected invalid input")
			}
		})
	}
}
func TestLinkAndProfile(t *testing.T) {
	t.Setenv("AWG_I2", "<r 15>")
	t.Setenv("AWG_CASCADE_ENDPOINT", "entry.example.com")
	t.Setenv("AWG_DNS", "172.29.172.253")
	c := fixture(t)
	priv, pub := keyPair()
	p := peer{Name: "Телефон", IP: "10.8.1.1", Enabled: true}
	p.rotate()
	m := profile(c, pub, p)
	native := m["config"].(string)
	if strings.Count(native, "\nDNS = ") != 1 || !strings.Contains(native, "\nDNS = 172.29.172.253\n") {
		t.Fatal("native profile must contain only the configured DNS server")
	}
	raw, e := base64.RawURLEncoding.DecodeString(strings.TrimPrefix(m["url"].(string), "vpn://"))
	if e != nil {
		t.Fatal(e)
	}
	z, e := zlib.NewReader(bytes.NewReader(raw[4:]))
	if e != nil {
		t.Fatal(e)
	}
	b, e := io.ReadAll(z)
	z.Close()
	if e != nil || len(b) != int(binary.BigEndian.Uint32(raw)) {
		t.Fatal("bad Qt payload")
	}
	var link struct {
		DNS1       string          `json:"dns1"`
		DNS2       json.RawMessage `json:"dns2"`
		Containers []struct {
			AWG struct {
				Last string `json:"last_config"`
			}
		}
	}
	if json.Unmarshal(b, &link) != nil || len(link.Containers) != 1 {
		t.Fatal("containers")
	}
	if link.DNS1 != c.DNS || link.DNS2 != nil {
		t.Fatal("connection link must contain only the configured DNS server")
	}
	var last struct{ Config string }
	if json.Unmarshal([]byte(link.Containers[0].AWG.Last), &last) != nil || last.Config != native {
		t.Fatal("profile mismatch")
	}
	for _, value := range []string{p.Private, p.PSK, pub, c.Params["HeaderProtectionKey"], "I2 = <r 15>", "entry.example.com:55424"} {
		if !strings.Contains(native, value) {
			t.Error("missing profile value")
		}
	}
	if bytes.Contains(b, []byte(priv)) || strings.Contains(serverConfig(c, priv, []peer{p}), "I2 =") {
		t.Fatal("server only or client only value crossed boundary")
	}
	checkProfileImages(t, m)
	p.Enabled = false
	if strings.Contains(serverConfig(c, priv, []peer{p}), p.Public) {
		t.Fatal("disabled peer")
	}
}
func TestIdentityAndAllocation(t *testing.T) {
	path := filepath.Join(t.TempDir(), "peers.db")
	s, e := openStore(path, "")
	if e != nil {
		t.Fatal(e)
	}
	p := peer{ID: "first", Name: "Телефон", IP: "10.8.1.1", Enabled: true, Filter: false}
	p.rotate()
	tx, e := s.db.Begin()
	if e != nil {
		t.Fatal(e)
	}
	if s.save(tx, p) != nil || tx.Commit() != nil {
		t.Fatal("save")
	}
	if e = s.db.Close(); e != nil {
		t.Fatal(e)
	}
	s, e = openStore(path, "")
	if e != nil {
		t.Fatal(e)
	}
	defer s.db.Close()
	var private, public, psk string
	if e = s.db.QueryRow("SELECT private_key, public_key, preshared_key FROM clients WHERE id=?", p.ID).Scan(&private, &public, &psk); e != nil {
		t.Fatal(e)
	}
	if private != p.Private || public != p.Public || psk != p.PSK {
		t.Fatal("database does not contain the original client keys in plain text")
	}
	rows, e := s.all()
	if e != nil || len(rows) != 1 || rows[0] != p {
		t.Fatal("restart changed peer")
	}
	addr, e := allocate("10.8.1.0/30", rows)
	if e != nil || addr != "10.8.1.2" {
		t.Fatal("address")
	}
	if _, e = allocate("10.8.1.0/30", append(rows, peer{IP: addr})); e == nil {
		t.Fatal("pool overflow")
	}
}
func TestTLS(t *testing.T) {
	ip, err := caddy("8.8.8.8", "", false)
	if err != nil || !strings.Contains(ip, "profile shortlived") || !strings.Contains(ip, "default_sni 8.8.8.8") {
		t.Fatal("ip certificate")
	}
	host, err := caddy("vpn.example.com", "ops@example.com", true)
	if err != nil || strings.Contains(host, "shortlived") || !strings.Contains(host, "staging") || !strings.Contains(host, "disable_redirects") {
		t.Fatal("domain certificate")
	}
}
func TestAccess(t *testing.T) {
	s := newWebServer(t.TempDir())
	s.sessions["expired"] = webSession{expires: time.Unix(1, 0)}
	h := s.handler()
	for _, tc := range []struct {
		method, path string
		code         int
	}{{"GET", "/api/v1/status", 401}, {"POST", "/api/v1/login", 403}, {"GET", "/api/v1/dns", 401}, {"GET", "/health", 200}} {
		r := httptest.NewRequest(tc.method, tc.path, nil)
		r.AddCookie(&http.Cookie{Name: cookieName, Value: "expired"})
		w := httptest.NewRecorder()
		h.ServeHTTP(w, r)
		if w.Code != tc.code {
			t.Errorf("%s %d", tc.path, w.Code)
		}
	}
}
