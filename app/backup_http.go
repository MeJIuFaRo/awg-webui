package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"mime"
	"net/http"
	"os"
	"time"
)

// All data access stays inside the existing service boundaries. The panel
// neither mounts the server identity nor needs Docker or host credentials.
type backupServices struct {
	agent, dns    *http.Client
	dir, guardDir string
}

func fetchBackup(ctx context.Context, client *http.Client, file *os.File, limit int64) error {
	req, err := http.NewRequestWithContext(ctx, "GET", "http://local/backup", nil)
	if err != nil {
		return err
	}
	res, err := client.Do(req)
	if err != nil {
		return err
	}
	defer res.Body.Close()
	if res.StatusCode != 200 {
		return errors.New("snapshot unavailable")
	}
	size, err := io.Copy(file, io.LimitReader(res.Body, limit+1))
	if err != nil || size == 0 || size > limit {
		return errArchive
	}
	return nil
}

func (b backupServices) capture(ctx context.Context, authDir string) (*configArchive, error) {
	a, err := newConfigArchive(b.dir)
	if err != nil {
		return nil, err
	}
	if a.accounts, err = exportAccounts(authDir); err == nil {
		err = fetchBackup(ctx, b.agent, a.vpn, maxVPNBytes)
	}
	if err == nil {
		err = fetchBackup(ctx, b.dns, a.dns, maxDNSBytes)
	}
	if err != nil {
		a.close()
		return nil, err
	}
	return a, nil
}

func sendBackup(ctx context.Context, client *http.Client, path string, file *os.File, host, acceptWarp bool, result any) error {
	info, err := file.Stat()
	if err != nil {
		return errArchive
	}
	req, err := http.NewRequestWithContext(ctx, "POST", "http://local/backup/"+path, io.NewSectionReader(file, 0, info.Size()))
	if err != nil {
		return errArchive
	}
	req.ContentLength = info.Size()
	if acceptWarp {
		req.Header.Set("X-Accept-Warp", "true")
	}
	if host {
		req.Header.Set("X-Restore-Host", "true")
	}
	res, err := client.Do(req)
	if err != nil {
		return errors.New("нет ответа от службы восстановления")
	}
	defer res.Body.Close()
	dec := json.NewDecoder(io.LimitReader(res.Body, 8192))
	if res.StatusCode != 200 {
		var problem struct{ Error string }
		if res.StatusCode == 400 && dec.Decode(&problem) == nil && problem.Error != "" {
			return errors.New(problem.Error)
		}
		return errors.New("служба не смогла применить настройки")
	}
	if result == nil {
		var status struct{ OK bool }
		if dec.Decode(&status) != nil || !status.OK {
			return errors.New("нет подтверждения DNS")
		}
	} else if dec.Decode(result) != nil {
		return errors.New("нет подтверждения VPN")
	}
	return nil
}

func (b backupServices) validate(ctx context.Context, a *configArchive) (vpnSummary, *accountBook, error) {
	var info vpnSummary
	book, err := parseAccountBackup(a.accounts)
	if err != nil {
		return info, nil, errors.New("повреждены учётные записи панели")
	}
	if err = sendBackup(ctx, b.agent, "validate", a.vpn, false, false, &info); err != nil {
		return info, nil, err
	}
	if err = sendBackup(ctx, b.dns, "validate", a.dns, false, false, nil); err != nil {
		return info, nil, err
	}
	return info, book, nil
}

func (b backupServices) restore(ctx context.Context, s *webServer, a *configArchive, host, acceptWarp bool, accounts *accountBook) (resultErr error) {
	old, err := b.capture(ctx, s.authDir)
	if err != nil {
		return errors.New("не удалось сохранить текущее состояние для отката")
	}
	defer old.close()
	_, previous, err := b.validate(ctx, old)
	if err != nil {
		return errors.New("не удалось проверить текущие настройки для отката")
	}
	if ctx.Err() != nil {
		return ctx.Err()
	}
	guard, err := lockRestore(ctx, b.guardDir)
	if err != nil {
		return errors.New("не удалось приостановить сбор статистики для восстановления")
	}
	defer guard.Close()
	defer func() {
		if !b.pendingRestore() {
			if err := b.clearRestoreMarker(); err != nil {
				resultErr = s.pauseForRecovery()
			}
		}
	}()
	if err = b.beginRestore(old, accounts != nil); err != nil {
		if b.pendingRestore() {
			return s.pauseForRecovery()
		}
		return errors.New("не удалось подготовить файл отката")
	}
	// Once a service begins applying a change, finish or compensate even if
	// updating the tunnel interrupts the browser connection.
	apply, cancel := context.WithTimeout(context.WithoutCancel(ctx), 3*time.Minute)
	defer cancel()
	var result vpnSummary
	vpnAttempted := false
	err = sendBackup(apply, b.dns, "restore", a.dns, false, false, nil)
	if err == nil {
		vpnAttempted = true
		err = sendBackup(apply, b.agent, "restore", a.vpn, host, acceptWarp, &result)
	}
	accountsAttempted := err == nil && accounts != nil
	if accountsAttempted {
		err = s.replaceAccounts(accounts, false)
	}
	if err == nil {
		err = b.finishRestore(accounts != nil)
		if err != nil && !b.pendingRestore() {
			// The journal was unlinked. Never start a rollback without it.
			return s.pauseForRecovery()
		}
	}
	if err == nil {
		if accountsAttempted {
			if err := discardStagedBootstrap(s.authDir); err != nil {
				log.Print("backup restore: bootstrap cleanup pending")
				return s.pauseForRecovery()
			}
		}
		return nil
	}

	rollback, stop := context.WithTimeout(context.Background(), 2*time.Minute)
	defer stop()
	dnsErr := sendBackup(rollback, b.dns, "restore", old.dns, false, false, nil)
	var vpnErr error
	if vpnAttempted {
		vpnErr = sendBackup(rollback, b.agent, "restore", old.vpn, true, false, &result)
	}
	var accountsErr error
	if accountsAttempted {
		accountsErr = s.replaceAccounts(previous, true)
	}
	if dnsErr != nil || vpnErr != nil || accountsErr != nil {
		log.Print("backup restore: manual verification of VPN and DNS required")
		return s.pauseForRecovery()
	}
	if err = b.finishRestore(accounts != nil); err != nil && !os.IsNotExist(err) {
		return s.pauseForRecovery()
	}
	return errors.New("восстановление отменено, прежние настройки возвращены")
}

func (s *webServer) registerBackup(mux *http.ServeMux, agent, dns *http.Client) {
	b := backupServices{agent: agent, dns: dns, dir: s.backupDir, guardDir: s.restoreDir}
	for _, op := range []string{"export", "inspect", "restore"} {
		mux.HandleFunc("POST /api/v1/backup/"+op, func(w http.ResponseWriter, r *http.Request) {
			if currentAccount(r).Role != administrator {
				failure(w, 403, "Недостаточно прав")
				return
			}
			if !s.backupMu.TryLock() {
				failure(w, 409, "Дождитесь завершения операции с архивом")
				return
			}
			defer s.backupMu.Unlock()
			if s.recoveryPending {
				failure(w, 503, errRecoveryPending.Error())
				return
			}
			rc := http.NewResponseController(w)
			_ = rc.SetReadDeadline(time.Now().Add(5 * time.Minute))
			_ = rc.SetWriteDeadline(time.Now().Add(10 * time.Minute))
			if op == "export" {
				if !s.configMu.TryLock() {
					failure(w, 409, "Сначала дождитесь сохранения изменений")
					return
				}
				a, err := b.capture(r.Context(), s.authDir)
				s.configMu.Unlock()
				if err != nil {
					failure(w, 503, "Не удалось получить резервную копию")
					return
				}
				defer a.close()
				if _, _, err = b.validate(r.Context(), a); err != nil {
					failure(w, 409, "Проверка резервной копии не пройдена: "+err.Error())
					return
				}
				w.Header().Set("Content-Type", "application/x-tar")
				w.Header().Set("Content-Disposition", fmt.Sprintf("attachment; filename=\"awg-webui-%s.tar\"", a.created.Format("20060102-150405")))
				w.Header().Set("Cache-Control", "private, no-store")
				if err = a.writeTo(w); err != nil {
					log.Print("backup export interrupted")
					panic(http.ErrAbortHandler)
				}
				return
			}
			kind, _, _ := mime.ParseMediaType(r.Header.Get("Content-Type"))
			if kind != "application/x-tar" {
				failure(w, 415, "Нужен архив .tar")
				return
			}
			if r.ContentLength > maxArchiveBytes {
				failure(w, 413, "Размер архива превышает 112 МиБ")
				return
			}
			a, err := newConfigArchive(b.dir)
			if err != nil {
				failure(w, 503, "Недоступно временное хранилище")
				return
			}
			defer a.close()
			if err = a.readFrom(r.Body); err != nil {
				failure(w, 400, errArchive.Error())
				return
			}
			info, book, err := b.validate(r.Context(), a)
			if err != nil {
				failure(w, 400, err.Error())
				return
			}
			if op == "inspect" {
				respond(w, 200, object{"host": info.Host, "port": info.Port, "clients": info.Clients, "accounts": len(book.Accounts) + 1, "created": a.created, "warpEnabled": info.WarpEnabled, "warpNeedsConsent": info.WarpNeedsConsent})
				return
			}
			for _, k := range []string{"X-Restore-Host", "X-Restore-Accounts"} {
				v := r.Header.Values(k)
				if len(v) != 1 || (v[0] != "false" && v[0] != "true") {
					failure(w, 400, "Укажите параметры восстановления")
					return
				}
			}
			if !s.configMu.TryLock() {
				failure(w, 409, "Сначала дождитесь сохранения изменений")
				return
			}
			defer s.configMu.Unlock()
			// A slow upload must not outlive the requesting admin's session.
			c, err := r.Cookie(cookieName)
			if err != nil {
				failure(w, 401, "Войдите заново")
				return
			}
			s.Lock()
			session := s.sessions[c.Value]
			s.Unlock()
			actor := currentAccount(r)
			live, err := loadAccounts(s.authDir)
			if err != nil {
				failure(w, 503, "Недоступны учётные записи")
				return
			}
			user, ok := live.lookup(actor.ID)
			if !ok || user.Role != administrator || session.id != actor.ID || !time.Now().Before(session.expires) || user.version() != session.version {
				failure(w, 401, "Войдите заново")
				return
			}
			if r.Header.Get("X-Restore-Accounts") != "true" {
				book = nil
			}
			if info.WarpNeedsConsent && r.Header.Get("X-Accept-Warp") != "true" {
				failure(w, 400, "Подтвердите условия Cloudflare для включения WARP")
				return
			}
			if err = b.restore(r.Context(), s, a, r.Header.Get("X-Restore-Host") == "true", info.WarpNeedsConsent, book); err != nil {
				failure(w, 500, err.Error())
				return
			}
			if book != nil {
				http.SetCookie(w, &http.Cookie{Name: cookieName, Path: "/", HttpOnly: true, Secure: true, SameSite: http.SameSiteStrictMode, MaxAge: -1})
			}
			respond(w, 200, object{"ok": true, "accountsReplaced": book != nil})
		})
	}
}
