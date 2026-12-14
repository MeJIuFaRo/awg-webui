package main

import (
	"bytes"
	"context"
	"crypto/sha256"
	"crypto/subtle"
	"crypto/tls"
	"encoding/json"
	"io"
	"log"
	"net"
	"net/http"
	"os"
	"strings"
	"sync"
	"time"
)

var agentRoutes = []string{
	"GET /api/v1/warp", "PUT /api/v1/warp",
	"GET /api/v1/status", "POST /api/v1/restart", "POST /api/v1/clients", "PATCH /api/v1/clients/{id}", "DELETE /api/v1/clients/{id}", "POST /api/v1/clients/{id}/rotate", "POST /api/v1/clients/{id}/profile",
}
var dnsRoutes = []string{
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
type webServer struct {
	sync.Mutex
	sessions    map[string]time.Time
	authVersion [32]byte
	rates       map[string]rate
	loginGate   chan struct{}
	certUntil   int64
	certCheck   time.Time
	traffic     trafficHistory
}

const cookieName = "__Host-awg"

func (s *webServer) login(w http.ResponseWriter, r *http.Request) {
	var v struct{ Username, Password string }
	if !decode(w, r, &v) {
		return
	}
	ip := r.Header.Get("X-Forwarded-For")
	if ip == "" {
		ip, _, _ = net.SplitHostPort(r.RemoteAddr)
	}
	now := time.Now()
	s.Lock()
	for k, a := range s.rates {
		if now.After(a.until) {
			delete(s.rates, k)
		}
	}
	for k, t := range s.sessions {
		if now.After(t) {
			delete(s.sessions, k)
		}
	}
	a := s.rates[ip]
	if a.count >= 6 || len(s.rates) > 4096 {
		s.Unlock()
		failure(w, 429, "Лимит попыток. Повторите через минуту")
		return
	}
	if a.count == 0 {
		a.until = now.Add(time.Minute)
	}
	a.count++
	s.rates[ip] = a
	s.Unlock()
	select {
	case s.loginGate <- struct{}{}:
		defer func() { <-s.loginGate }()
	default:
		failure(w, 429, "Повторите вход позже")
		return
	}
	var c credential
	b, e := os.ReadFile("/auth/admin.json")
	if e != nil || json.Unmarshal(b, &c) != nil {
		failure(w, 503, "Сервис входа недоступен")
		return
	}
	ok := subtle.ConstantTimeCompare(c.Hash, passwordHash(v.Password, c.Salt))
	if ok != 1 || c.Username != v.Username {
		failure(w, 401, "Неверный логин или пароль")
		return
	}
	key := token()
	s.Lock()
	if s.authVersion != sha256.Sum256(b) {
		clear(s.sessions)
		s.authVersion = sha256.Sum256(b)
	}
	s.sessions[key] = now.Add(8 * time.Hour)
	delete(s.rates, ip)
	s.Unlock()
	http.SetCookie(w, &http.Cookie{Name: cookieName, Value: key, Path: "/", HttpOnly: true, Secure: true, SameSite: http.SameSiteStrictMode, MaxAge: 28800})
	respond(w, 200, object{"ok": true})
}
func (s *webServer) expiry(host string) int64 {
	s.Lock()
	defer s.Unlock()
	if time.Since(s.certCheck) < time.Minute {
		return s.certUntil
	}
	s.certCheck = time.Now()
	conn, e := tls.DialWithDialer(&net.Dialer{Timeout: 2500 * time.Millisecond}, "tcp", "edge:443", &tls.Config{ServerName: host, MinVersion: tls.VersionTLS12})
	if e != nil {
		return 0
	}
	defer conn.Close()
	s.certUntil = conn.ConnectionState().PeerCertificates[0].NotAfter.Unix()
	return s.certUntil
}
func (s *webServer) proxy(client *http.Client) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if r.URL.RawPath != "" || strings.ContainsAny(r.URL.Path, "?#%\\") {
			failure(w, 400, "Некорректный адрес")
			return
		}
		maxBody := int64(512 * 1024)
		if strings.HasPrefix(r.URL.Path, "/api/v1/dns/lists") {
			maxBody = 40 << 20
		}
		data, e := io.ReadAll(http.MaxBytesReader(w, r.Body, maxBody))
		if e != nil {
			failure(w, 413, "Слишком большой запрос")
			return
		}
		req, e := http.NewRequestWithContext(r.Context(), r.Method, "http://local"+r.URL.Path, bytes.NewReader(data))
		if e != nil {
			failure(w, 400, "Ошибка запроса")
			return
		}
		req.Header.Set("Content-Type", "application/json")
		resp, e := client.Do(req)
		if e != nil {
			failure(w, 503, "Сервис временно недоступен")
			return
		}
		defer resp.Body.Close()
		if r.Method != "GET" {
			log.Printf("%s %d", r.Pattern, resp.StatusCode)
		}
		if resp.StatusCode == http.StatusOK && r.Pattern == "POST /api/v1/clients/{id}/profile" {
			profileResponse(w, resp.Body)
			return
		}
		if r.URL.Path == "/api/v1/status" && resp.StatusCode == 200 {
			var v object
			if json.NewDecoder(resp.Body).Decode(&v) != nil {
				failure(w, 502, "Ошибка агента")
				return
			}
			h, _ := v["host"].(string)
			v["expires"] = s.expiry(h)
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
	mux.HandleFunc("POST /api/v1/login", s.login)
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
	mux.HandleFunc("GET /api/v1/traffic", s.traffic.handle)
	for _, p := range agentRoutes {
		mux.HandleFunc(p, s.proxy(agentClient))
	}
	for _, p := range dnsRoutes {
		mux.HandleFunc(p, s.proxy(dnsClient))
	}
	mux.HandleFunc("GET /health", func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(200) })
	mux.Handle("GET /", http.FileServer(http.Dir("/web")))
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		h := w.Header()
		h.Set("Content-Security-Policy", "default-src 'self'; script-src 'self'; style-src 'self' 'unsafe-inline'; img-src 'self' data:; object-src 'none'; frame-ancestors 'none'; base-uri 'none'; form-action 'self'")
		h.Set("Referrer-Policy", "no-referrer")
		h.Set("X-Content-Type-Options", "nosniff")
		h.Set("X-Frame-Options", "DENY")
		h.Set("Cache-Control", "no-store")
		if strings.HasPrefix(r.URL.Path, "/api/") {
			if r.Method != "GET" && (r.Header.Get("X-AWG") != "1" || r.Header.Get("Sec-Fetch-Site") == "cross-site" || (r.Header.Get("Origin") != "" && r.Header.Get("Origin") != "https://"+r.Host)) {
				failure(w, 403, "Недопустимый источник запроса")
				return
			}
			if r.URL.Path != "/api/v1/login" {
				c, e := r.Cookie(cookieName)
				if e != nil {
					failure(w, 401, "Войдите в панель")
					return
				}
				b, err := os.ReadFile("/auth/admin.json")
				s.Lock()
				valid := err == nil && s.authVersion == sha256.Sum256(b) && s.sessions[c.Value].After(time.Now())
				s.Unlock()
				if !valid {
					failure(w, 401, "Сессия истекла")
					return
				}
			}
		}
		mux.ServeHTTP(w, r)
	})
}
func webMain() error {
	s := webServer{sessions: map[string]time.Time{}, rates: map[string]rate{}, loginGate: make(chan struct{}, 1)}
	s.traffic.path = "/traffic/history.db"
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go s.traffic.collect(ctx, unixClient(sockAgent))
	server := &http.Server{Addr: ":8080", Handler: s.handler(), ReadHeaderTimeout: 5 * time.Second, ReadTimeout: 45 * time.Second, WriteTimeout: 130 * time.Second, IdleTimeout: 65 * time.Second, MaxHeaderBytes: 32768}
	return server.ListenAndServe()
}
