package main

import (
	"bytes"
	"crypto/tls"
	"crypto/x509"
	"encoding/json"
	"errors"
	"io"
	"net"
	"net/http"
	"os"
	"regexp"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/MeJIuFaRo/awg-webui/loglevel"
)

var agentRoutes = []string{
	"GET /api/v1/native-admin",
	"GET /api/v1/warp", "PUT /api/v1/warp",
	"GET /api/v1/status", "POST /api/v1/restart", "POST /api/v1/clients", "PATCH /api/v1/clients/{id}", "DELETE /api/v1/clients/{id}", "POST /api/v1/clients/{id}/rotate", "POST /api/v1/clients/{id}/profile",
}
var dnsRoutes = []string{
	"POST /api/v1/dns/rules/import",
	"POST /api/v1/dns/cache/clear", "POST /api/v1/dns/stats/reset",
	"GET /api/v1/dns", "PATCH /api/v1/dns", "POST /api/v1/dns/lists", "PATCH /api/v1/dns/lists/{id}", "DELETE /api/v1/dns/lists/{id}", "POST /api/v1/dns/refresh", "PUT /api/v1/dns/order", "PUT /api/v1/dns/rules", "POST /api/v1/dns/check",
}

func respond(w http.ResponseWriter, code int, v any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(code)
	json.NewEncoder(w).Encode(v)
}
func failure(w http.ResponseWriter, code int, msg string) { respond(w, code, object{"error": msg}) }
func decode(w http.ResponseWriter, r *http.Request, v any) bool {
	d := json.NewDecoder(http.MaxBytesReader(w, r.Body, 8192))
	d.DisallowUnknownFields()
	if d.Decode(v) != nil || d.Decode(&struct{}{}) != io.EOF {
		failure(w, 400, "Проверьте поля запроса")
		return false
	}
	return true
}

type rate struct {
	until time.Time
	count int
}
type certificateInfo struct {
	expires int64
	status  string
	staging bool
}
type webServer struct {
	sync.Mutex
	apiCalls     atomic.Uint64
	apiTime      atomic.Int64
	proxyErrors  atomic.Uint64
	configMu     sync.RWMutex
	backupMu     sync.Mutex
	authDir      string
	backupDir    string
	restoreDir   string
	eventsClient *http.Client
	certClient   *http.Client
	combinedTLS  bool
	uiBuild      string
	updates      *updateManager
	relays       *relayManager
	sessions     map[string]webSession
	rates        map[string]rate
	loginGate    chan struct{}
	certMu       sync.Mutex
	certHost     string
	cert         certificateInfo
	certCheck    time.Time

	// Written under both configMu and backupMu. Readers hold either lock.
	recoveryPending bool
}

const cookieName = "__Host-awg"

var uiBuildPattern = regexp.MustCompile(`^[0-9a-f]{64}$`)

func readUIBuild(path string) string {
	raw, err := os.ReadFile(path)
	id := strings.TrimSpace(string(raw))
	if err != nil || !uiBuildPattern.MatchString(id) {
		return ""
	}
	return id
}

func newWebServer(dir string) *webServer {
	events := unixClient(eventSocket)
	events.Timeout = 13 * time.Second
	certClient := unixClient("/run/awg-tls/control.sock")
	certClient.Timeout = 10 * time.Second
	return &webServer{
		authDir: dir, backupDir: dir, restoreDir: dir, eventsClient: events, certClient: certClient, updates: newUpdateManager(dir),
		uiBuild:  readUIBuild("/web/ui-build"),
		relays:   newRelayManager(dir),
		sessions: map[string]webSession{}, rates: map[string]rate{}, loginGate: make(chan struct{}, 1),
	}
}
func (s *webServer) certificate(addr, host string) certificateInfo {
	if host == "" {
		return certificateInfo{status: "unknown"}
	}
	s.certMu.Lock()
	defer s.certMu.Unlock()
	if s.certHost == host && time.Since(s.certCheck) < time.Minute {
		return s.cert
	}
	s.cert = probeCertificate(addr, &tls.Config{ServerName: host, MinVersion: tls.VersionTLS12})
	s.certHost = host
	s.certCheck = time.Now()
	return s.cert
}

func probeCertificate(addr string, config *tls.Config) certificateInfo {
	conn, err := tls.DialWithDialer(&net.Dialer{Timeout: 2500 * time.Millisecond}, "tcp", addr, config)
	var certificates []*x509.Certificate
	status := "trusted"
	if err == nil {
		defer conn.Close()
		certificates = conn.ConnectionState().PeerCertificates
	} else {
		var verifyErr *tls.CertificateVerificationError
		if !errors.As(err, &verifyErr) {
			return certificateInfo{status: "unknown"}
		}
		certificates = verifyErr.UnverifiedCertificates
		status = "untrusted"
	}
	if len(certificates) == 0 {
		return certificateInfo{status: "unknown"}
	}
	leaf := certificates[0]
	if bytes.Equal(leaf.RawIssuer, leaf.RawSubject) &&
		leaf.CheckSignature(leaf.SignatureAlgorithm, leaf.RawTBSCertificate, leaf.Signature) == nil {
		return certificateInfo{expires: leaf.NotAfter.Unix(), status: "self_signed"}
	}
	return certificateInfo{
		expires: leaf.NotAfter.Unix(),
		status:  status,
		staging: strings.HasPrefix(leaf.Issuer.CommonName, "(STAGING) "),
	}
}
func (s *webServer) proxy(client *http.Client) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if r.Pattern == "GET /api/v1/native-admin" && !s.combinedTLS && r.TLS == nil {
			failure(w, http.StatusForbidden, "Недостаточно прав")
			return
		}
		if r.URL.RawPath != "" || strings.ContainsAny(r.URL.Path, "?#%\\") {
			failure(w, 400, "Некорректный адрес")
			return
		}
		maxBody := int64(512 * 1024)
		if strings.HasPrefix(r.URL.Path, "/api/v1/dns/lists") {
			maxBody = 40 << 20
		} else if r.URL.Path == "/api/v1/dns/rules/import" || r.URL.Path == "/api/v1/dns/rules" {
			maxBody = 2 << 20
		}
		data, e := io.ReadAll(http.MaxBytesReader(w, r.Body, maxBody))
		if e != nil {
			failure(w, 413, "Слишком большой запрос")
			return
		}
		if r.Pattern == "POST /api/v1/clients/{id}/profile" {
			var code string
			data, code = s.relays.profileRequest(data)
			if code != "" {
				failure(w, 400, code)
				return
			}
		}
		req, e := http.NewRequestWithContext(r.Context(), r.Method, "http://local"+r.URL.Path, bytes.NewReader(data))
		if e != nil {
			failure(w, 400, "Ошибка запроса")
			return
		}
		req.Header.Set("Content-Type", "application/json")
		if r.Pattern == "GET /api/v1/events" || r.Pattern == trafficRoute {
			req.URL.RawQuery = r.URL.RawQuery
		}
		if strings.HasPrefix(r.URL.Path, "/api/v1/time") {
			// Only the authenticated session can select a user's time zone.
			who := currentAccount(r)
			req.Header.Set("X-Panel-Account", who.ID)
			req.Header.Set("X-Panel-Role", who.Role)
		}
		resp, e := client.Do(req)
		if e != nil {
			s.proxyErrors.Add(1)
			failure(w, 503, "Сервис временно недоступен")
			return
		}
		defer resp.Body.Close()
		if resp.StatusCode >= 500 {
			s.proxyErrors.Add(1)
		}
		if r.Method != "GET" {
			loglevel.Infof("%s %d", r.Pattern, resp.StatusCode)
		}
		if resp.StatusCode == http.StatusOK && r.Pattern == "POST /api/v1/clients/{id}/profile" {
			profileResponse(w, resp.Body)
			return
		}
		if r.URL.Path == "/api/v1/warp" && currentAccount(r).Role == moderator && resp.StatusCode == 200 {
			var v warpStatus
			if json.NewDecoder(resp.Body).Decode(&v) != nil {
				failure(w, 502, "Ошибка агента")
				return
			}
			status := func(g gatewayState) object { return object{"state": g.State, "healthy": g.Healthy} }
			respond(w, 200, object{"enabled": v.Enabled, "active": v.Active, "wgcf": status(v.WGCF), "masque": status(v.Masque)})
			return
		}
		if r.URL.Path == "/api/v1/status" && resp.StatusCode == 200 {
			var v object
			if json.NewDecoder(resp.Body).Decode(&v) != nil {
				failure(w, 502, "Ошибка агента")
				return
			}
			h, _ := v["host"].(string)
			if panelHost, _ := v["panelHost"].(string); panelHost != "" {
				h = panelHost
			}
			addr := "edge:443"
			if s.combinedTLS {
				addr = "127.0.0.1:443"
			}
			cert := s.certificate(addr, h)
			v["certificateManagement"] = s.combinedTLS
			v["expires"] = cert.expires
			v["certStatus"] = cert.status
			v["certStaging"] = cert.staging
			v["composeProject"] = os.Getenv("AWG_COMPOSE_PROJECT")
			if s.uiBuild != "" {
				v["uiBuild"] = s.uiBuild
			} else {
				delete(v, "uiBuild")
			}
			respond(w, 200, v)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(resp.StatusCode)
		io.Copy(w, resp.Body)
	}
}
func (s *webServer) handler() http.Handler {
	mux := http.NewServeMux()
	registerSpeed(mux)
	s.registerAccounts(mux)
	s.registerUpdates(mux)
	s.registerCertificate(mux)
	s.registerRelays(mux)
	mux.HandleFunc("POST /api/v1/logout", func(w http.ResponseWriter, r *http.Request) {
		if c, e := r.Cookie(cookieName); e == nil {
			s.Lock()
			delete(s.sessions, c.Value)
			s.Unlock()
		}
		http.SetCookie(w, &http.Cookie{Name: cookieName, Path: "/", HttpOnly: true, Secure: true, SameSite: http.SameSiteStrictMode, MaxAge: -1})
		respond(w, 200, object{"ok": true})
	})
	agentClient := unixClient(sockAgent)
	s.registerBackup(mux, agentClient, dnsClient)
	for _, p := range agentRoutes {
		mux.HandleFunc(p, s.proxy(agentClient))
	}
	for _, p := range dnsRoutes {
		mux.HandleFunc(p, s.proxy(dnsClient))
	}
	for _, p := range eventRoutes {
		mux.HandleFunc(p, s.proxy(s.eventsClient))
	}
	public := http.NewServeMux()
	public.HandleFunc("GET /update-progress/{id}", s.updates.progress)
	protected := s.authorize(mux)
	public.HandleFunc("/api/", func(w http.ResponseWriter, r *http.Request) {
		start := time.Now()
		protected.ServeHTTP(w, r)
		s.apiTime.Add(time.Since(start).Microseconds())
		s.apiCalls.Add(1)
	})
	public.HandleFunc("GET /{$}", panelIndex("/web/index.html", os.Getenv("AWG_UI_LANG"), s.uiBuild))
	public.HandleFunc("GET /health", func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(200) })
	static := http.NewServeMux()
	static.Handle("GET /", http.FileServer(http.Dir("/web")))
	public.Handle("/", static)
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		h := w.Header()
		h.Set("Content-Security-Policy", "default-src 'self'; script-src 'self'; style-src 'self' 'unsafe-inline'; img-src 'self' data:; object-src 'none'; frame-ancestors 'none'; base-uri 'none'; form-action 'self'")
		h.Set("Referrer-Policy", "no-referrer")
		h.Set("X-Content-Type-Options", "nosniff")
		h.Set("X-Frame-Options", "DENY")
		h.Set("Cache-Control", "no-store")
		if s.uiBuild != "" {
			h.Set("X-AWG-UI-Build", s.uiBuild)
		}
		public.ServeHTTP(w, r)
	})
}
func webMain(combinedTLS bool) error {
	if err := initializeWeb(); err != nil {
		return err
	}
	s := newWebServer("/auth")
	s.combinedTLS = combinedTLS
	loglevel.Diagnostics(func() {
		n := s.apiCalls.Load()
		mean := s.apiTime.Load() / int64(max(n, 1))
		loglevel.Debugf("Panel API since start: requests=%d mean_us=%d upstream_failures=%d", n, mean, s.proxyErrors.Load())
	})
	s.backupDir = "/auth/backups"
	s.restoreDir = restoreStateDir
	if err := os.MkdirAll(s.backupDir, 0700); err != nil {
		return err
	}
	backup := backupServices{agent: unixClient(sockAgent), dns: dnsClient, dir: s.backupDir, guardDir: s.restoreDir}
	if err := backup.recover(s); err != nil {
		return errors.New("не удалось завершить откат настроек при запуске")
	}
	go s.updates.schedule()
	// Older Compose files use a separate proxy on the private Docker network.
	addr := ":8080"
	if combinedTLS {
		addr = "127.0.0.1:8080"
	}
	server := &http.Server{Addr: addr, Handler: s.handler(), ReadHeaderTimeout: 5 * time.Second, ReadTimeout: 45 * time.Second, WriteTimeout: 130 * time.Second, IdleTimeout: 65 * time.Second, MaxHeaderBytes: 32768}
	return server.ListenAndServe()
}
