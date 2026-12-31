package main

import (
	"archive/tar"
	"bytes"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"
)

const backupHTTPRoot = "/api/v1/backup/"

type backupHTTPPart struct {
	name string
	data string
	kind byte
}

// Build fixtures independently of the production archive writer.
func backupHTTPTar(t *testing.T, parts ...backupHTTPPart) []byte {
	t.Helper()
	var buf bytes.Buffer
	tw := tar.NewWriter(&buf)
	for _, p := range parts {
		h := &tar.Header{Name: p.name, Typeflag: p.kind, Size: int64(len(p.data)), Mode: 0600, Format: tar.FormatUSTAR}
		if p.kind == tar.TypeSymlink || p.kind == tar.TypeLink {
			h.Linkname = "vpn.json"
		}
		if err := tw.WriteHeader(h); err != nil {
			t.Fatal(err)
		}
		if _, err := io.WriteString(tw, p.data); err != nil {
			t.Fatal(err)
		}
	}
	if err := tw.Close(); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

func backupHTTPDNS(t *testing.T, name string) []backupHTTPPart {
	t.Helper()
	body := "0.0.0.0 " + name + ".test\n"
	digest := fmt.Sprintf("%x", sha256.Sum256([]byte(body)))
	cfg := fmt.Sprintf(`{"enabled":true,"autoUpdate":false,"updateTime":"04:30","lists":[{"id":"local","name":"Local","url":"","enabled":true,"count":1,"updated":"","error":"","digest":%q}],"rules":[]}`, digest)
	return []backupHTTPPart{{"config.json", cfg, tar.TypeReg}, {digest + ".rules", body, tar.TypeReg}}
}

// Each transport accepts the two known snapshots byte-for-byte, including
// the DNS tar reconstructed by the web service. No real sockets are used.
type backupHTTPSocket struct {
	archive, local, live []byte
	dns                  bool
	calls, rejectWrites  int
	restoreHost          []bool
	frozen               bool
}

func (s *backupHTTPSocket) RoundTrip(r *http.Request) (*http.Response, error) {
	s.calls++
	if r.Body != nil {
		defer r.Body.Close()
	}
	if r.URL.Host != "local" {
		return nil, errors.New("unexpected backup destination")
	}
	w := httptest.NewRecorder()
	switch r.Method + " " + r.URL.Path {
	case "POST /backup/freeze", "POST /backup/thaw":
		if s.dns {
			return nil, errors.New("unexpected DNS barrier")
		}
		s.frozen = r.URL.Path == "/backup/freeze"
		w.WriteHeader(http.StatusNoContent)
	case "GET /backup":
		w.Write(s.live)
	case "POST /backup/validate", "POST /backup/restore":
		raw, err := io.ReadAll(r.Body)
		if err != nil || int64(len(raw)) != r.ContentLength || (!bytes.Equal(raw, s.local) && !bytes.Equal(raw, s.archive)) {
			http.Error(w, "unknown snapshot", 400)
			break
		}
		if r.URL.Path == "/backup/restore" {
			s.restoreHost = append(s.restoreHost, r.Header.Get("X-Restore-Host") == "true")
			s.live = raw
			// A service may have applied the change before reporting failure.
			if s.rejectWrites > 0 {
				s.rejectWrites--
				http.Error(w, "apply failed", 500)
				break
			}
		}
		if s.dns {
			io.WriteString(w, `{"ok":true}`)
		} else {
			w.Write(raw)
		}
	default:
		return nil, errors.New("unexpected backup method or path")
	}
	return w.Result(), nil
}

type backupHTTPFixture struct {
	server      *webServer
	services    backupServices
	agent, dns  *backupHTTPSocket
	anon, admin accountHTTPClient
	owner       accountHTTPIdentity
}

func newBackupHTTPFixture(t *testing.T) *backupHTTPFixture {
	t.Helper()
	s := newWebServer(seedLegacyHTTPAccount(t, accountHTTPLegacyPassword))
	s.backupDir = t.TempDir()
	s.restoreDir = t.TempDir()
	agent := &backupHTTPSocket{
		archive: []byte(`{"host":"source.example","port":31456,"clients":3,"warpEnabled":true,"warpNeedsConsent":true}`),
		local:   []byte(`{"host":"local.example","clients":1,"warpNeedsConsent":false}`),
	}
	dns := &backupHTTPSocket{
		dns:     true,
		archive: backupHTTPTar(t, backupHTTPDNS(t, "source")...),
		local:   backupHTTPTar(t, backupHTTPDNS(t, "local")...),
	}
	agent.live, dns.live = agent.archive, dns.archive
	b := backupServices{agent: &http.Client{Transport: agent}, dns: &http.Client{Transport: dns}, dir: s.backupDir, guardDir: s.restoreDir}
	mux := http.NewServeMux()
	s.registerAccounts(mux)
	s.registerBackup(mux, b.agent, b.dns)
	anon := accountHTTPClient{handler: s.authorize(mux)}
	admin, owner := anon.login(t, "admin", accountHTTPLegacyPassword, administrator)
	return &backupHTTPFixture{s, b, agent, dns, anon, admin, owner}
}

func (f *backupHTTPFixture) export(t *testing.T) []byte {
	t.Helper()
	w := f.admin.call(t, "POST", backupHTTPRoot+"export", nil, 200)
	if w.Header().Get("Content-Type") != "application/x-tar" || !strings.Contains(w.Header().Get("Cache-Control"), "no-store") ||
		!strings.HasPrefix(w.Header().Get("Content-Disposition"), "attachment;") || !strings.Contains(w.Header().Get("Content-Disposition"), ".tar") {
		t.Fatal("missing archive download or cache controls")
	}
	return w.Body.Bytes()
}

func (f *backupHTTPFixture) upload(t *testing.T, op string, data []byte, status int, flags ...bool) *httptest.ResponseRecorder {
	t.Helper()
	r := f.admin.request(t, "POST", backupHTTPRoot+op, bytes.NewReader(data))
	r.Header.Set("Content-Type", "application/x-tar")
	if op == "restore" {
		r.Header.Set("X-Accept-Warp", "true")
	}
	for i, flag := range flags {
		r.Header.Set([]string{"X-Restore-Host", "X-Restore-Accounts"}[i], strconv.FormatBool(flag))
	}
	w := f.admin.serve(r)
	requireAccountHTTPStatus(t, r, w, status)
	return w
}

func (f *backupHTTPFixture) checkClean(t *testing.T) {
	t.Helper()
	if f.agent.frozen {
		t.Fatal("native operations remain blocked")
	}
	for _, dir := range []string{f.services.dir, f.services.guardDir} {
		if files, err := os.ReadDir(dir); err != nil || len(files) != 0 {
			t.Fatalf("unexpected files in the restore directories: %v, %v", files, err)
		}
	}
}

func TestBackupHTTPExportInspectAndRoles(t *testing.T) {
	f := newBackupHTTPFixture(t)
	user := f.admin.create(t, "reader", "moderator test password", moderator)
	mod, _ := f.anon.login(t, user.Username, "moderator test password", moderator)
	for _, op := range []string{"export", "inspect", "restore"} {
		f.anon.call(t, "POST", backupHTTPRoot+op, nil, 401)
		mod.call(t, "POST", backupHTTPRoot+op, unreadableAccountProxyBody{}, 403)
	}
	if f.agent.calls+f.dns.calls != 0 {
		t.Fatal("unauthorized request reached a service")
	}
	data := f.export(t)
	accounts, err := exportAccounts(f.server.authDir)
	if err != nil {
		t.Fatal(err)
	}
	want := map[string]string{"vpn.json": string(f.agent.archive), "accounts.json": string(accounts)}
	for _, part := range backupHTTPDNS(t, "source") {
		want["dns/"+part.name] = part.data
	}
	var manifest struct {
		Format  string
		Created time.Time
		SHA256  map[string]string
	}
	tr := tar.NewReader(bytes.NewReader(data))
	seen := map[string]bool{}
	hashes := map[string]string{}
	for {
		h, err := tr.Next()
		if err == io.EOF {
			break
		}
		if err != nil || h.Format != tar.FormatUSTAR || h.Typeflag != tar.TypeReg || h.Linkname != "" || h.Mode != 0600 || seen[h.Name] {
			t.Fatalf("invalid exported member: %v, %v", h, err)
		}
		seen[h.Name] = true
		raw, err := io.ReadAll(tr)
		if err != nil {
			t.Fatal(err)
		}
		if h.Name == "manifest.json" {
			if err := json.Unmarshal(raw, &manifest); err != nil {
				t.Fatal(err)
			}
			continue
		}
		if expected, ok := want[h.Name]; !ok || string(raw) != expected {
			t.Fatalf("unexpected member or contents: %s", h.Name)
		}
		hashes[h.Name] = fmt.Sprintf("%x", sha256.Sum256(raw))
	}
	if len(hashes) != len(want) || manifest.Format != "awg-webui-config-v1" || manifest.Created.IsZero() || !maps.Equal(hashes, manifest.SHA256) {
		t.Fatal("missing member, incorrect manifest or incorrect SHA-256")
	}
	f.agent.live, f.dns.live = f.agent.local, f.dns.local
	local := f.admin.create(t, "local", "local test password", moderator)
	w := f.upload(t, "inspect", data, 200)
	var preview struct {
		Host              string
		Clients, Accounts int
		Port              int
		Created           time.Time
		WarpNeedsConsent  bool
		WarpEnabled       bool
	}
	decodeAccountHTTPResponse(t, w, &preview)
	if preview.Host != "source.example" || preview.Port != 31456 || preview.Clients != 3 || preview.Accounts != 2 || !preview.WarpEnabled || !preview.WarpNeedsConsent || !preview.Created.Equal(manifest.Created) {
		t.Fatalf("unexpected archive summary: %+v", preview)
	}
	if len(f.agent.restoreHost)+len(f.dns.restoreHost) != 0 {
		t.Fatal("preview or export applied a backup")
	}
	f.admin.checkList(t, f.owner, user, local)
	mod.checkSession(t, user)
	f.checkClean(t)
}

func TestBackupHTTPRejectsMalformedUploads(t *testing.T) {
	f := newBackupHTTPFixture(t)
	valid := f.export(t)
	accounts, err := exportAccounts(f.server.authDir)
	if err != nil {
		t.Fatal(err)
	}
	// Recompute the manifest for malformed entries to exercise name, type,
	// duplicate and payload checks independently of checksum rejection.
	pack := func(extra ...backupHTTPPart) []byte {
		parts := []backupHTTPPart{{"vpn.json", string(f.agent.archive), tar.TypeReg}, {"accounts.json", string(accounts), tar.TypeReg}}
		for _, p := range backupHTTPDNS(t, "source") {
			p.name = "dns/" + p.name
			parts = append(parts, p)
		}
		parts = append(parts, extra...)
		hashes := map[string]string{}
		for _, p := range parts {
			hashes[p.name] = fmt.Sprintf("%x", sha256.Sum256([]byte(p.data)))
		}
		raw, err := json.Marshal(object{"format": "awg-webui-config-v1", "created": "2026-01-01T00:00:00Z", "sha256": hashes})
		if err != nil {
			t.Fatal(err)
		}
		return backupHTTPTar(t, append(parts, backupHTTPPart{"manifest.json", string(raw), tar.TypeReg})...)
	}
	f.upload(t, "inspect", pack(), 200)
	link := "dns/" + strings.Repeat("a", 64) + ".rules"
	bad := map[string][]byte{
		"empty":             nil,
		"not tar":           []byte("not an archive"),
		"missing end block": valid[:len(valid)-512],
		"trailing archive":  append(bytes.Clone(valid), valid...),
		"unexpected file":   pack(backupHTTPPart{"notes.txt", "x", tar.TypeReg}),
		"absolute path":     pack(backupHTTPPart{"/vpn.json", "x", tar.TypeReg}),
		"traversal":         pack(backupHTTPPart{"dns/../vpn.json", "x", tar.TypeReg}),
		"duplicate":         pack(backupHTTPPart{"vpn.json", string(f.agent.archive), tar.TypeReg}),
		"symlink":           pack(backupHTTPPart{link, "", tar.TypeSymlink}),
		"hard link":         pack(backupHTTPPart{link, "", tar.TypeLink}),
		"wrong digest":      bytes.Replace(valid, []byte("source.example"), []byte("edited.example"), 1),
	}
	accounts = []byte(`{"accounts":[]}`)
	bad["invalid accounts with valid checksum"] = pack()
	calls := f.agent.calls + f.dns.calls
	for name, data := range bad {
		t.Run(name, func(t *testing.T) {
			f.upload(t, "inspect", data, 400)
			f.upload(t, "restore", data, 400, true, true)
		})
	}
	f.admin.call(t, "POST", backupHTTPRoot+"inspect", bytes.NewReader(valid), 415)
	if f.agent.calls+f.dns.calls != calls {
		t.Fatal("invalid archive reached a backend")
	}
	f.admin.checkSession(t, f.owner)
	f.checkClean(t)
}

func TestBackupHTTPRestoreFlagsAndRollback(t *testing.T) {
	f := newBackupHTTPFixture(t)
	data := f.export(t)
	local := f.admin.create(t, "local", "local test password", moderator)
	f.agent.live, f.dns.live = f.agent.local, f.dns.local
	f.upload(t, "restore", data, 400)
	f.upload(t, "restore", data, 400, true)
	noConsent := f.admin.request(t, "POST", backupHTTPRoot+"restore", bytes.NewReader(data))
	noConsent.Header.Set("Content-Type", "application/x-tar")
	noConsent.Header.Set("X-Restore-Host", "true")
	noConsent.Header.Set("X-Restore-Accounts", "true")
	requireAccountHTTPStatus(t, noConsent, f.admin.serve(noConsent), 400)
	for _, value := range []string{"yes", "true"} {
		r := f.admin.request(t, "POST", backupHTTPRoot+"restore", bytes.NewReader(data))
		r.Header.Set("Content-Type", "application/x-tar")
		r.Header.Set("X-Restore-Host", "false")
		r.Header.Set("X-Restore-Accounts", value)
		if value == "true" {
			r.Header.Add("X-Restore-Accounts", "false")
		}
		requireAccountHTTPStatus(t, r, f.admin.serve(r), 400)
	}
	if len(f.agent.restoreHost)+len(f.dns.restoreHost) != 0 {
		t.Fatal("invalid flags triggered a restore")
	}
	f.agent.rejectWrites = 1
	f.upload(t, "restore", data, 500, false, true)
	if !bytes.Equal(f.agent.live, f.agent.local) || !bytes.Equal(f.dns.live, f.dns.local) ||
		!slices.Equal(f.agent.restoreHost, []bool{false, true}) || len(f.dns.restoreHost) != 2 {
		t.Fatal("failed VPN restore did not roll both services back to their original snapshots")
	}
	f.admin.checkList(t, f.owner, local)
	f.checkClean(t)

	for _, flags := range []struct{ host, accounts bool }{{false, false}, {true, false}, {false, true}, {true, true}} {
		f.agent.live, f.dns.live = f.agent.local, f.dns.local
		f.agent.restoreHost, f.dns.restoreHost = nil, nil
		replaceHost, replaceAccounts := flags.host, flags.accounts
		w := f.upload(t, "restore", data, 200, replaceHost, replaceAccounts)
		var result struct{ OK, AccountsReplaced bool }
		decodeAccountHTTPResponse(t, w, &result)
		if !result.OK || result.AccountsReplaced != replaceAccounts || !slices.Equal(f.agent.restoreHost, []bool{replaceHost}) ||
			!slices.Equal(f.dns.restoreHost, []bool{false}) || !bytes.Equal(f.agent.live, f.agent.archive) || !bytes.Equal(f.dns.live, f.dns.archive) {
			t.Fatal("restore did not honor independent host and account flags")
		}
		if !replaceAccounts {
			f.admin.checkList(t, f.owner, local)
		} else {
			if cookie := accountHTTPResponseCookie(t, w); cookie.Value != "" || cookie.MaxAge >= 0 {
				t.Fatal("account replacement did not expire the session cookie")
			}
			f.admin.call(t, "GET", "/api/v1/session", nil, 401)
			f.admin, f.owner = f.anon.login(t, "admin", accountHTTPLegacyPassword, administrator)
			f.admin.checkList(t, f.owner)
			local = f.admin.create(t, "local", "local test password", moderator)
		}
		f.checkClean(t)
	}
}

func TestBackupHTTPFailedRollbackPausesChanges(t *testing.T) {
	f := newBackupHTTPFixture(t)
	data := f.export(t)
	f.agent.live, f.dns.live = f.agent.local, f.dns.local
	f.agent.rejectWrites = 2 // both the restore and its compensation fail
	f.upload(t, "restore", data, 500, true, true)
	if !restoreInProgress(f.services.guardDir) || !f.services.pendingRestore() || !f.agent.frozen {
		t.Fatal("collector barrier or retry journal missing")
	}
	calls := f.agent.calls + f.dns.calls
	f.admin.checkSession(t, f.owner)
	f.admin.call(t, "POST", "/api/v1/accounts", unreadableAccountProxyBody{}, 503)
	f.admin.call(t, "POST", backupHTTPRoot+"export", nil, 503)
	f.upload(t, "restore", data, 503, true, true)
	if calls != f.agent.calls+f.dns.calls {
		t.Fatal("a second operation reached a backend before recovery")
	}
	restarted := newWebServer(f.server.authDir)
	if err := f.services.recover(restarted); err != nil {
		t.Fatal(err)
	}
	anon := accountHTTPClient{handler: restarted.handler()}
	admin, _ := anon.login(t, "admin", accountHTTPLegacyPassword, administrator)
	admin.create(t, "after-recovery", "test passphrase", moderator)
	f.checkClean(t)
}

func TestBackupHTTPCommitDiscardsBootstrap(t *testing.T) {
	f := newBackupHTTPFixture(t)
	dir, secretDir := f.server.authDir, t.TempDir()
	if err := saveBootstrap(dir, secretDir, []byte(accountHTTPLegacyPassword)); err != nil {
		t.Fatal(err)
	}
	data := f.export(t)
	f.upload(t, "restore", data, 200, false, false)
	if _, err := bootstrapPassword(dir, secretDir); err != nil {
		t.Fatal("restore without accounts retired the bootstrap")
	}
	f.upload(t, "restore", data, 200, false, true)
	for _, name := range []string{"bootstrap", stagedBootstrap} {
		if _, err := os.Lstat(filepath.Join(dir, name)); !os.IsNotExist(err) {
			t.Fatalf("committed restore retained %s", name)
		}
	}
	f.checkClean(t)
}

func TestBackupHTTPRecoverBootstrap(t *testing.T) {
	for _, identical := range []bool{false, true} {
		t.Run(fmt.Sprintf("identical=%t", identical), func(t *testing.T) {
			f := newBackupHTTPFixture(t)
			dir, secretDir := t.TempDir(), t.TempDir()
			if err := initializeAccounts(dir, secretDir, "admin", ""); err != nil {
				t.Fatal(err)
			}
			initial, err := bootstrapPassword(dir, secretDir)
			if err != nil {
				t.Fatal(err)
			}
			original := checkEncryptedBootstrap(t, dir, secretDir, initial)
			b := f.services
			old, err := b.capture(t.Context(), dir)
			if err != nil {
				t.Fatal(err)
			}
			defer old.close()
			if err := b.beginRestore(old, true); err != nil {
				t.Fatal(err)
			}
			book, err := parseAccountBackup(old.accounts)
			if err != nil {
				t.Fatal(err)
			}
			if !identical {
				book.credential = backupTestVerifier("replacement")
			}
			if err := newWebServer(dir).replaceAccounts(book, false); err != nil {
				t.Fatal(err)
			}
			// A full Compose restart can run init before the web process.
			if err := initializeAccounts(dir, secretDir, "admin", ""); err != nil {
				t.Fatal(err)
			}
			if _, err := bootstrapPassword(dir, secretDir); err == nil {
				t.Fatal("bootstrap available before recovery")
			}
			if err := b.recover(newWebServer(dir)); err != nil {
				t.Fatal(err)
			}
			if got, err := bootstrapPassword(dir, secretDir); err != nil || got != initial {
				t.Fatal("rollback lost the generated password")
			}
			if !bytes.Equal(checkEncryptedBootstrap(t, dir, secretDir, initial), original) {
				t.Fatal("rollback replaced the encrypted bootstrap")
			}
			if _, err := os.Lstat(filepath.Join(dir, stagedBootstrap)); !os.IsNotExist(err) {
				t.Fatal("bootstrap side file retained after recovery")
			}
			f.checkClean(t)
		})
	}
}

func TestBackupHTTPRecoverInterruptedRestore(t *testing.T) {
	for _, accounts := range []bool{false, true} {
		t.Run(fmt.Sprintf("accounts=%t", accounts), func(t *testing.T) {
			f := newBackupHTTPFixture(t)
			b := f.services
			old, err := b.capture(t.Context(), f.server.authDir)
			if err != nil {
				t.Fatal(err)
			}
			defer old.close()
			if err := b.beginRestore(old, accounts); err != nil {
				t.Fatal(err)
			}
			f.agent.live, f.dns.live = f.agent.local, f.dns.local
			f.admin.create(t, "later", "later test password", moderator)
			restarted := newWebServer(f.server.authDir)
			f.agent.rejectWrites = 1
			if err := b.recover(restarted); err == nil {
				t.Fatal("startup ignored a failed recovery")
			}
			if stat, err := os.Stat(b.journal(accounts)); err != nil || stat.Mode().Perm() != 0600 {
				t.Fatal("retry journal missing or exposed")
			}
			if err := b.recover(restarted); err != nil {
				t.Fatal(err)
			}
			book, err := loadAccounts(restarted.authDir)
			want := 1
			if accounts {
				want = 0
			}
			if err != nil || len(book.Accounts) != want {
				t.Fatal("startup recovery ignored the account flag")
			}
			if !bytes.Equal(f.agent.live, f.agent.archive) || !bytes.Equal(f.dns.live, f.dns.archive) || !slices.Equal(f.agent.restoreHost, []bool{true, true}) {
				t.Fatal("incomplete recovery of DNS, VPN or original host")
			}
			f.checkClean(t)
			calls := f.agent.calls + f.dns.calls
			if err := b.recover(restarted); err != nil || calls != f.agent.calls+f.dns.calls {
				t.Fatal("recovery ran again without a pending journal")
			}
		})
	}
}
