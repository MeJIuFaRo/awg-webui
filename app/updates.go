package main

import (
	"context"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"syscall"
	"time"
)

const (
	updateEndpoint = "https://api.github.com/repos/MeJIuFaRo/awg-webui/releases/latest"
	updateSettings = "updates.json"
	updateRunDir   = "/run/awg-webui-update"
)

var (
	releasePattern = regexp.MustCompile(`^v(0|[1-9][0-9]{0,8})\.(0|[1-9][0-9]{0,8})\.(0|[1-9][0-9]{0,8})$`)
	updateID       = regexp.MustCompile(`^[0-9a-f]{32}$`)
)

// Compare the three decimal components, not the Docker tag or AWG version.
func newerRelease(candidate, installed string) bool {
	a, b := releasePattern.FindStringSubmatch(candidate), releasePattern.FindStringSubmatch(installed)
	if a == nil || b == nil {
		return false
	}
	for i := 1; i <= 3; i++ {
		if len(a[i]) != len(b[i]) {
			return len(a[i]) > len(b[i])
		}
		if a[i] != b[i] {
			return a[i] > b[i]
		}
	}
	return false
}

type updatePrefs struct {
	Automatic bool   `json:"automatic"`
	Latest    string `json:"latest"`
	CheckedAt int64  `json:"checkedAt"`
	Error     string `json:"error,omitempty"`
}

type updateJob struct {
	ID      string `json:"id"`
	Version string `json:"version"`
	Phase   string `json:"phase"`
	Percent int    `json:"percent"`
}

type updateManager struct {
	mu       sync.Mutex
	prefs    updatePrefs
	dir      string
	runDir   string
	current  string
	client   *http.Client
	wake     chan struct{}
	checking bool
	attempt  time.Time
}

func newUpdateManager(dir string) *updateManager {
	raw, _ := os.ReadFile("/web/release-version")
	u := &updateManager{
		dir: dir, runDir: updateRunDir, current: strings.TrimSpace(string(raw)),
		wake: make(chan struct{}, 1),
		client: &http.Client{Timeout: 10 * time.Second, CheckRedirect: func(*http.Request, []*http.Request) error {
			return http.ErrUseLastResponse
		}},
	}
	var saved updatePrefs
	if raw, err := readAuthFile(dir, updateSettings); err == nil && json.Unmarshal(raw, &saved) == nil {
		u.prefs = saved
	}
	return u
}

func (u *updateManager) saveLocked(prefs updatePrefs) error {
	data, err := json.Marshal(prefs)
	if err != nil {
		return err
	}
	if err = writeAuthFile(u.dir, updateSettings, data, true); err == nil {
		u.prefs = prefs
	}
	return err
}

func (u *updateManager) connected() bool {
	info, err := os.Lstat(filepath.Join(u.runDir, "control.sock"))
	return err == nil && info.Mode()&os.ModeSocket != 0
}

func (u *updateManager) lockWrites() (*os.File, error) {
	lock, err := tryRestoreLock(u.runDir, syscall.LOCK_SH)
	if errors.Is(err, os.ErrNotExist) {
		// Older deployments and local development can run without the update volume.
		return nil, nil
	}
	return lock, err
}

func (u *updateManager) job() *updateJob {
	raw, err := readAuthFile(u.runDir, "status.json")
	var job updateJob
	if err != nil || len(raw) > 1024 || json.Unmarshal(raw, &job) != nil ||
		!updateID.MatchString(job.ID) || !releasePattern.MatchString(job.Version) ||
		job.Percent < 0 || job.Percent > 100 {
		return nil
	}
	switch job.Phase {
	case "done", "failed", "rolled_back", "manual":
	case "queued", "verify", "pull", "apply", "health", "rollback":
		// A killed helper must not leave the UI stuck on an abandoned task.
		if info, err := os.Stat(filepath.Join(u.runDir, "status.json")); err == nil && time.Since(info.ModTime()) > 51*time.Minute {
			job.Phase = "failed"
		}
	default:
		return nil
	}
	return &job
}

// A web recreation invalidates login cookies. The random 128-bit handle
// provides read access to this job's four public fields only.
func (u *updateManager) progress(w http.ResponseWriter, r *http.Request) {
	if id := r.PathValue("id"); updateID.MatchString(id) {
		if job := u.job(); job != nil && job.ID == id {
			respond(w, http.StatusOK, job)
			return
		}
	}
	http.NotFound(w, r)
}

func (u *updateManager) status(w http.ResponseWriter) {
	u.mu.Lock()
	prefs := u.prefs
	u.mu.Unlock()
	respond(w, http.StatusOK, struct {
		updatePrefs
		Current    string     `json:"current"`
		Available  bool       `json:"available"`
		CanInstall bool       `json:"canInstall"`
		Job        *updateJob `json:"job,omitempty"`
	}{prefs, u.current, newerRelease(prefs.Latest, u.current), u.connected(), u.job()})
}

// The release endpoint is fixed. Never forward cookies, client-supplied URLs
// or raw response text to the UI or to the host installer.
func (u *updateManager) latest(ctx context.Context) (string, string) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, updateEndpoint, nil)
	if err != nil {
		return "", "invalid"
	}
	req.Header.Set("Accept", "application/vnd.github+json")
	req.Header.Set("User-Agent", "awg-webui/"+u.current)
	resp, err := u.client.Do(req)
	if err != nil {
		return "", "offline"
	}
	defer resp.Body.Close()
	if resp.StatusCode == 403 || resp.StatusCode == 429 {
		return "", "retry"
	}
	if resp.StatusCode != 200 {
		return "", "offline"
	}
	var data struct {
		Tag        string `json:"tag_name"`
		Draft      bool   `json:"draft"`
		Prerelease bool   `json:"prerelease"`
	}
	const limit = 512 << 10
	raw, err := io.ReadAll(io.LimitReader(resp.Body, limit+1))
	if err != nil || len(raw) > limit || json.Unmarshal(raw, &data) != nil ||
		data.Draft || data.Prerelease || !releasePattern.MatchString(data.Tag) {
		return "", "invalid"
	}
	return data.Tag, ""
}

func (u *updateManager) check(ctx context.Context, auto bool) string {
	u.mu.Lock()
	p := u.prefs
	if auto && (!p.Automatic || (p.Error == "" && time.Since(time.Unix(p.CheckedAt, 0)) < 24*time.Hour) ||
		time.Since(u.attempt) < time.Hour) {
		u.mu.Unlock()
		return ""
	}
	if !releasePattern.MatchString(u.current) {
		u.mu.Unlock()
		return "invalid"
	}
	if u.checking || time.Since(u.attempt) < time.Minute {
		u.mu.Unlock()
		if p.Error == "" && time.Since(time.Unix(p.CheckedAt, 0)) < time.Minute {
			return ""
		}
		return "retry"
	}
	u.checking = true
	u.attempt = time.Now()
	u.mu.Unlock()

	tag, code := u.latest(ctx)
	u.mu.Lock()
	defer u.mu.Unlock()
	u.checking = false
	lock, err := u.lockWrites()
	if errors.Is(err, syscall.EWOULDBLOCK) {
		u.attempt = time.Time{}
		return "busy"
	}
	if err != nil {
		return "unavailable"
	}
	if lock != nil {
		defer lock.Close()
	}
	p = u.prefs // An administrator may have disabled the schedule during the request.
	p.Error = code
	if code == "" {
		p.Latest = tag
		p.CheckedAt = time.Now().Unix()
	}
	if u.saveLocked(p) != nil {
		return "unavailable"
	}
	return code
}

func (u *updateManager) schedule() {
	tick := time.NewTicker(time.Minute)
	defer tick.Stop()
	for {
		u.check(context.Background(), true)
		select {
		case <-tick.C:
		case <-u.wake:
		}
	}
}

func (u *updateManager) start(ctx context.Context, version string) (*updateJob, string) {
	u.mu.Lock()
	p := u.prefs
	u.mu.Unlock()
	if p.Error != "" || version != p.Latest || !newerRelease(version, u.current) ||
		time.Since(time.Unix(p.CheckedAt, 0)) > 25*time.Hour {
		return nil, "changed"
	}
	if !u.connected() {
		return nil, "manual"
	}
	conn, err := (&net.Dialer{Timeout: 2 * time.Second}).DialContext(ctx, "unix", filepath.Join(u.runDir, "control.sock"))
	if err != nil {
		return nil, "unavailable"
	}
	defer conn.Close()
	conn.SetDeadline(time.Now().Add(8 * time.Second))
	job := &updateJob{ID: hex.EncodeToString(randomBytes(16)), Version: version, Phase: "queued"}
	if json.NewEncoder(conn).Encode(object{"version": version, "id": job.ID}) != nil {
		return nil, "unavailable"
	}
	var reply struct {
		Accepted bool   `json:"accepted"`
		Error    string `json:"error"`
	}
	if json.NewDecoder(io.LimitReader(conn, 512)).Decode(&reply) != nil {
		return nil, "unavailable"
	}
	if !reply.Accepted {
		if reply.Error == "busy" || reply.Error == "manual" {
			return nil, reply.Error
		}
		return nil, "unavailable"
	}
	return job, ""
}

func (s *webServer) registerUpdates(mux *http.ServeMux) {
	u := s.updates
	mux.HandleFunc("GET /api/v1/updates", func(w http.ResponseWriter, _ *http.Request) { u.status(w) })
	mux.HandleFunc("PUT /api/v1/updates", func(w http.ResponseWriter, r *http.Request) {
		var input struct{ Automatic *bool }
		if !decode(w, r, &input) {
			return
		}
		if input.Automatic == nil {
			failure(w, 400, "invalid")
			return
		}
		u.mu.Lock()
		p := u.prefs
		p.Automatic = *input.Automatic
		err := u.saveLocked(p)
		u.mu.Unlock()
		if err != nil {
			failure(w, 503, "unavailable")
			return
		}
		if p.Automatic {
			select {
			case u.wake <- struct{}{}:
			default:
			}
		}
		u.status(w)
	})
	mux.HandleFunc("POST /api/v1/updates/check", func(w http.ResponseWriter, r *http.Request) {
		var input struct{}
		if !decode(w, r, &input) {
			return
		}
		if code := u.check(r.Context(), false); code == "busy" {
			failure(w, http.StatusConflict, code)
			return
		} else if code != "" {
			failure(w, 503, code)
			return
		}
		u.status(w)
	})
	mux.HandleFunc("POST /api/v1/updates/install", func(w http.ResponseWriter, r *http.Request) {
		var input struct{ Version string }
		if !decode(w, r, &input) {
			return
		}
		if !s.backupMu.TryLock() {
			failure(w, 409, "busy")
			return
		}
		defer s.backupMu.Unlock()
		// Recheck after reading the confirmation. A password reset in a different
		// session must not leave the original administrator authorized to install.
		lock, err := lockAccounts(s.authDir)
		if err != nil {
			failure(w, 503, "unavailable")
			return
		}
		defer lock.Close()
		if !s.liveAdministrator(w, r) {
			return
		}
		if job, code := u.start(r.Context(), input.Version); code != "" {
			failure(w, 409, code)
		} else {
			respond(w, http.StatusAccepted, job)
		}
	})
}
