package main

import (
	"context"
	"net"
	"net/http"
	"strings"
	"time"
)

type webSession struct {
	id      string
	version [32]byte
	expires time.Time
}

type accountContext struct{}

// Only the signed-in user receives their own language preference.
type sessionIdentity struct {
	identity
	Language string `json:"language,omitempty"`
}

type principal struct {
	sessionIdentity
	version [32]byte
}

func currentAccount(r *http.Request) principal {
	a, _ := r.Context().Value(accountContext{}).(principal)
	return a
}

// Call under the account writer lock or the exclusive configuration lock.
func (s *webServer) liveAdministrator(w http.ResponseWriter, r *http.Request) bool {
	c, err := r.Cookie(cookieName)
	if err != nil {
		failure(w, 401, "Войдите заново")
		return false
	}
	s.Lock()
	session := s.sessions[c.Value]
	s.Unlock()
	actor := currentAccount(r)
	live, err := loadAccounts(s.authDir)
	if err != nil {
		failure(w, 503, "Недоступны учётные записи")
		return false
	}
	user, ok := live.lookup(actor.ID)
	if !ok || user.Role != administrator || session.id != actor.ID || !time.Now().Before(session.expires) ||
		user.version() != session.version || actor.version != session.version {
		failure(w, 401, "Войдите заново")
		return false
	}
	return true
}

// Compare the matched method and route, not a path prefix. New endpoints
// are restricted to administrators until explicitly granted here.
func moderatorRoute(pattern string) bool {
	switch pattern {
	case "GET /api/v1/session", "POST /api/v1/logout", "PUT /api/v1/password", "PUT /api/v1/language",
		"GET /api/v1/status", "GET /api/v1/traffic", "GET /api/v1/warp", "GET /api/v1/relay-options",
		"GET /api/v1/events", "GET /api/v1/time", "PUT /api/v1/time",
		"GET /api/v1/speed/ping", "GET /api/v1/speed/download", "POST /api/v1/speed/upload",
		"POST /api/v1/clients", "PATCH /api/v1/clients/{id}", "DELETE /api/v1/clients/{id}",
		"POST /api/v1/clients/{id}/rotate", "POST /api/v1/clients/{id}/profile":
		return true
	}
	return false
}

func (s *webServer) authorize(api *http.ServeMux) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != "GET" && (r.Header.Get("X-AWG") != "1" || r.Header.Get("Sec-Fetch-Site") == "cross-site" || (r.Header.Get("Origin") != "" && r.Header.Get("Origin") != "https://"+r.Host)) {
			failure(w, 403, "Недопустимый источник запроса")
			return
		}
		_, pattern := api.Handler(r)
		// During an export snapshot or a restore, exclude competing writes
		// through either management socket and changes to account credentials.
		if r.Method != "GET" && !strings.HasPrefix(pattern, "POST /api/v1/backup/") && pattern != "POST /api/v1/speed/upload" {
			if !s.configMu.TryRLock() {
				failure(w, 409, "Выполняется резервное копирование или восстановление")
				return
			}
			defer s.configMu.RUnlock()
			if s.recoveryPending {
				failure(w, 503, errRecoveryPending.Error())
				return
			}
		}
		if pattern == "POST /api/v1/login" {
			api.ServeHTTP(w, r)
			return
		}
		c, err := r.Cookie(cookieName)
		if err != nil {
			failure(w, 401, "Войдите в панель")
			return
		}
		s.Lock()
		session := s.sessions[c.Value]
		s.Unlock()
		if !session.expires.After(time.Now()) {
			failure(w, 401, "Сессия истекла")
			return
		}
		b, err := loadAccounts(s.authDir)
		if err != nil {
			failure(w, 503, "Сервис входа недоступен")
			return
		}
		a, ok := b.lookup(session.id)
		if !ok || session.version != a.version() {
			failure(w, 401, "Сессия истекла")
			return
		}
		if a.Role != administrator && !(a.Role == moderator && moderatorRoute(pattern)) {
			failure(w, 403, "Недостаточно прав")
			return
		}
		// The updater and cold backups lock the shared directory, even while the control socket is absent.
		if r.Method != "GET" && pattern != "POST /api/v1/updates/install" && pattern != "POST /api/v1/logout" &&
			pattern != "POST /api/v1/updates/check" {
			lock, err := s.updates.lockWrites()
			if err != nil {
				failure(w, 409, "Выполняется обновление, резервное копирование или восстановление")
				return
			}
			if lock != nil {
				defer lock.Close()
			}
		}
		user := sessionIdentity{a.public(), b.Languages[a.ID]}
		ctx := context.WithValue(r.Context(), accountContext{}, principal{user, session.version})
		api.ServeHTTP(w, r.WithContext(ctx))
	})
}

func (s *webServer) attempt(key string) bool {
	now := time.Now()
	s.Lock()
	defer s.Unlock()
	for k, a := range s.rates {
		if !now.Before(a.until) {
			delete(s.rates, k)
		}
	}
	for k, t := range s.sessions {
		if !now.Before(t.expires) {
			delete(s.sessions, k)
		}
	}
	a := s.rates[key]
	if a.count >= 6 || len(s.rates) > 4096 {
		return false
	}
	if a.count == 0 {
		a.until = now.Add(time.Minute)
	}
	a.count++
	s.rates[key] = a
	return true
}

// All password operations share one memory budget, including account creation.
func (s *webServer) beginHash(w http.ResponseWriter) bool {
	select {
	case s.loginGate <- struct{}{}:
		return true
	default:
		failure(w, 429, "Повторите через минуту")
		return false
	}
}

func (s *webServer) login(w http.ResponseWriter, r *http.Request) {
	var v struct{ Username, Password string }
	if !decode(w, r, &v) {
		return
	}
	ip := r.Header.Get("X-Forwarded-For")
	if ip == "" {
		ip, _, _ = net.SplitHostPort(r.RemoteAddr)
	}
	if !s.beginHash(w) {
		return
	}
	defer func() { <-s.loginGate }()
	if !s.attempt(ip) {
		failure(w, 429, "Лимит попыток. Повторите через минуту")
		return
	}
	b, err := loadAccounts(s.authDir)
	if err != nil {
		failure(w, 503, "Сервис входа недоступен")
		return
	}
	// Spend the same Argon2 work on an unknown login.
	a, ok := b.find(v.Username)
	if !ok {
		a = b.primary()
	}
	if !a.matches(v.Password) || !ok || a.Username != v.Username {
		failure(w, 401, "Неверный логин или пароль")
		return
	}
	key := token()
	s.Lock()
	s.sessions[key] = webSession{a.ID, a.version(), time.Now().Add(8 * time.Hour)}
	// Refund only this attempt. A valid login to one account must not
	// clear failed attempts against other accounts from this address.
	if budget := s.rates[ip]; budget.count > 1 {
		budget.count--
		s.rates[ip] = budget
	} else {
		delete(s.rates, ip)
	}
	s.Unlock()
	http.SetCookie(w, &http.Cookie{Name: cookieName, Value: key, Path: "/", HttpOnly: true, Secure: true, SameSite: http.SameSiteStrictMode, MaxAge: 28800})
	respond(w, 200, struct {
		sessionIdentity
		OK              bool `json:"ok"`
		LoginTipsHidden bool `json:"loginTipsHidden,omitempty"`
	}{
		sessionIdentity: sessionIdentity{a.public(), b.Languages[a.ID]},
		OK:              true,
		LoginTipsHidden: a.Role == administrator && b.LoginTipsHidden[a.ID],
	})
}

func (s *webServer) registerAccounts(mux *http.ServeMux) {
	mux.HandleFunc("POST /api/v1/login", s.login)
	mux.HandleFunc("GET /api/v1/session", func(w http.ResponseWriter, r *http.Request) { respond(w, 200, currentAccount(r).sessionIdentity) })
	mux.HandleFunc("PUT /api/v1/language", s.changeLanguage)
	mux.HandleFunc("PUT /api/v1/login-tips", s.changeLoginTips)
	mux.HandleFunc("GET /api/v1/accounts", func(w http.ResponseWriter, r *http.Request) {
		b, err := loadAccounts(s.authDir)
		if err != nil {
			failure(w, 503, "Не удалось получить список учётных записей")
			return
		}
		respond(w, 200, object{"accounts": b.identities()})
	})
	mux.HandleFunc("POST /api/v1/accounts", s.createAccount)
	mux.HandleFunc("PUT /api/v1/accounts/{id}/password", s.changePassword)
	mux.HandleFunc("PUT /api/v1/password", s.changePassword)
}

func (s *webServer) changeLoginTips(w http.ResponseWriter, r *http.Request) {
	var input struct {
		Hidden *bool `json:"hidden"`
	}
	if !decode(w, r, &input) {
		return
	}
	if input.Hidden == nil {
		failure(w, 400, "Проверьте поля запроса")
		return
	}
	id := currentAccount(r).ID
	if expected := r.Header.Values("X-AWG-Account"); len(expected) != 1 || expected[0] != id {
		failure(w, 409, "Войдите заново")
		return
	}
	if s.editAccounts(w, r, func(b *accountBook) bool {
		if !s.liveAdministrator(w, r) {
			return false
		}
		if *input.Hidden {
			if b.LoginTipsHidden == nil {
				b.LoginTipsHidden = make(map[string]bool)
			}
			b.LoginTipsHidden[id] = true
		} else {
			delete(b.LoginTipsHidden, id)
		}
		return true
	}) {
		respond(w, 200, input)
	}
}

func (s *webServer) editCredentials(w http.ResponseWriter, r *http.Request, fn func(*accountBook) bool) bool {
	if !s.beginHash(w) {
		return false
	}
	defer func() { <-s.loginGate }()
	return s.editAccounts(w, r, fn)
}

// Re-read and re-authorize under the writer lock in case another administrator
// reset the actor's password while the request body was still being read.
func (s *webServer) editAccounts(w http.ResponseWriter, r *http.Request, fn func(*accountBook) bool) bool {
	lock, err := lockAccounts(s.authDir)
	if err != nil {
		failure(w, 503, "Хранилище учётных записей недоступно")
		return false
	}
	defer lock.Close()
	b, err := loadAccounts(s.authDir)
	if err != nil {
		failure(w, 503, "Хранилище учётных записей недоступно")
		return false
	}
	actor := currentAccount(r)
	if a, ok := b.lookup(actor.ID); !ok || a.version() != actor.version {
		failure(w, 401, "Сессия истекла")
		return false
	}
	if !fn(b) {
		return false
	}
	if err = b.save(s.authDir); err != nil {
		failure(w, 503, "Не удалось сохранить учётные записи")
		return false
	}
	return true
}

const passwordRule = "Пароль должен содержать от 8 до 256 символов"

func (s *webServer) createAccount(w http.ResponseWriter, r *http.Request) {
	var v struct{ Username, Password, Role string }
	if !decode(w, r, &v) {
		return
	}
	if !loginName.MatchString(v.Username) {
		failure(w, 400, "Логин должен содержать от 1 до 64 букв, цифр или знаков . _ -")
		return
	}
	if v.Role != administrator && v.Role != moderator {
		failure(w, 400, "Выберите уровень доступа")
		return
	}
	if !validPassword(v.Password) {
		failure(w, 400, passwordRule)
		return
	}
	var created identity
	if s.editCredentials(w, r, func(b *accountBook) bool {
		if _, ok := b.find(v.Username); ok {
			failure(w, 409, "Этот логин уже используется")
			return false
		}
		a := account{token(), v.Role, newCredential(v.Username, v.Password)}
		b.Accounts = append(b.Accounts, a)
		created = a.public()
		return true
	}) {
		respond(w, 201, created)
	}
}

func (s *webServer) changePassword(w http.ResponseWriter, r *http.Request) {
	actor := currentAccount(r)
	target := r.PathValue("id")
	own := target == ""
	var password, current string
	if own {
		var v struct{ CurrentPassword, Password string }
		if !decode(w, r, &v) {
			return
		}
		current, password, target = v.CurrentPassword, v.Password, actor.ID
	} else {
		if actor.Role != administrator || target == actor.ID {
			failure(w, 403, "Свой пароль можно изменить только с подтверждением текущего")
			return
		}
		var v struct{ Password string }
		if !decode(w, r, &v) {
			return
		}
		password = v.Password
	}
	if !validPassword(password) {
		failure(w, 400, passwordRule)
		return
	}
	var previous [32]byte
	if !s.editCredentials(w, r, func(b *accountBook) bool {
		a, ok := b.lookup(target)
		if !ok {
			failure(w, 404, "Учётная запись не найдена")
			return false
		}
		if own {
			if !s.attempt("password:" + target) {
				failure(w, 429, "Лимит попыток. Повторите через минуту")
				return false
			}
			if !a.matches(current) {
				failure(w, 403, "Неверный текущий пароль")
				return false
			}
			if current == password {
				failure(w, 400, "Новый пароль совпадает с текущим")
				return false
			}
		}
		previous = a.version()
		update := newCredential(a.Username, password)
		if target == primaryID {
			b.credential = update
		} else {
			for i, item := range b.Accounts {
				if item.ID == target {
					b.Accounts[i].credential = update
					break
				}
			}
		}
		return true
	}) {
		return
	}
	if target == primaryID {
		// The command that prints the bootstrap checks the current hash too.
		_ = removeBootstrap(s.authDir)
	}
	s.Lock()
	for key, sess := range s.sessions {
		if sess.id == target && sess.version == previous {
			delete(s.sessions, key)
		}
	}
	delete(s.rates, "password:"+target)
	s.Unlock()
	if own {
		http.SetCookie(w, &http.Cookie{Name: cookieName, Path: "/", HttpOnly: true, Secure: true, SameSite: http.SameSiteStrictMode, MaxAge: -1})
	}
	respond(w, 200, object{"ok": true})
}
