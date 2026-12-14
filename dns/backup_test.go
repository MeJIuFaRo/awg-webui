package main

import (
	"archive/tar"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http/httptest"
	"net/netip"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"sync"
	"testing"
)

func dnsBackup(t *testing.T, s *service) []byte {
	t.Helper()
	w := httptest.NewRecorder()
	s.control().ServeHTTP(w, httptest.NewRequest("GET", "/backup", nil))
	if w.Code != 200 || w.Header().Get("Content-Type") != "application/x-tar" {
		t.Fatalf("GET /backup: %d %s", w.Code, w.Body)
	}
	return w.Body.Bytes()
}

func backupPost(t *testing.T, s *service, path string, body []byte, success bool) {
	t.Helper()
	w := httptest.NewRecorder()
	s.control().ServeHTTP(w, httptest.NewRequest("POST", "/backup/"+path, bytes.NewReader(body)))
	var response struct {
		OK    bool   `json:"ok"`
		Error string `json:"error"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &response); err != nil ||
		(w.Code == 200) != success || response.OK != success || (response.Error == "") != success {
		t.Fatalf("POST /backup/%s: %d %s", path, w.Code, w.Body)
	}
}

func TestBackupRoundTrip(t *testing.T) {
	src := testService(t, t.TempDir())
	h := src.control()
	request(t, h, "PUT", "/exemptions", `{"ips":["10.1.1.1"]}`, 200)
	request(t, h, "PATCH", apiRoot, `{"enabled":true,"autoUpdate":true,"updateTime":"23:08"}`, 200)
	request(t, h, "POST", apiRoot+"/lists", `{"name":"manual","text":"block.test\n||tracker.test^"}`, 200)
	src.fetch = func(context.Context, string, int64) (string, error) {
		return "block.test\n||tracker.test^", nil
	}
	request(t, h, "POST", apiRoot+"/lists", `{"name":"mirror","url":"https://example.com/list","enabled":false}`, 200)
	request(t, h, "PUT", apiRoot+"/rules", `{"rules":[{"domain":"example.test","upstreams":["1.1.1.1"]}]}`, 200)
	data := dnsBackup(t, src)
	var names []string
	reader := tar.NewReader(bytes.NewReader(data))
	for {
		hdr, err := reader.Next()
		if err == io.EOF {
			break
		}
		if err != nil {
			t.Fatal(err)
		}
		names = append(names, hdr.Name)
	}
	if !reflect.DeepEqual(names, []string{"config.json", src.current().cfg.Lists[0].Digest + ".rules"}) {
		t.Fatalf("wrong archive members: %v", names)
	}
	dir := t.TempDir()
	dst := testService(t, dir)
	request(t, dst.control(), "PUT", "/exemptions", `{"ips":["10.1.1.2"]}`, 200)
	request(t, dst.control(), "POST", apiRoot+"/lists", `{"name":"old","text":"old.test"}`, 200)
	dst.fetch = func(context.Context, string, int64) (string, error) {
		t.Fatal("restore attempted an external fetch")
		return "", nil
	}
	stats := dst.stats.Load()
	stats.queries.Add(17)
	stats.blocked.Add(2)
	old := dst.current()
	backupPost(t, dst, "validate", data, true)
	if dst.current() != old || !reflect.DeepEqual(testService(t, dir).current().cfg, old.cfg) {
		t.Fatal("validation modified live or persistent state")
	}
	backupPost(t, dst, "restore", data, true)
	if dst.stats.Load() != stats || stats.queries.Load() != 17 || stats.blocked.Load() != 2 || dst.current().cache == old.cache {
		t.Fatal("restore reset counters or retained stale cached answers")
	}
	for _, restored := range []*service{dst, testService(t, dir)} {
		if !bytes.Equal(dnsBackup(t, restored), data) ||
			!reflect.DeepEqual(*restored.exempt.Load(), map[netip.Addr]bool{netip.MustParseAddr("10.1.1.2"): true}) {
			t.Fatal("restore changed backup contents or replaced AWG exemptions")
		}
		out, err := restored.check(t.Context(), checkRequest{IP: "10.1.1.1", Domain: "block.test", Type: "A"})
		if err != nil || !out.Blocked || out.List != "manual" {
			t.Fatalf("restored filter not active: %+v, %v", out, err)
		}
	}
	if _, err := os.Stat(filepath.Join(dir, old.cfg.Lists[0].Digest+".rules")); !os.IsNotExist(err) {
		t.Fatalf("unused rules not pruned: %v", err)
	}
}

type backupEntry struct {
	name, data string
	kind       byte
}

func makeBackup(t *testing.T, files ...backupEntry) []byte {
	t.Helper()
	var buf bytes.Buffer
	w := tar.NewWriter(&buf)
	for _, f := range files {
		h := &tar.Header{Name: f.name, Size: int64(len(f.data)), Typeflag: f.kind, Mode: 0600}
		if f.kind == tar.TypeSymlink || f.kind == tar.TypeLink {
			h.Linkname = "config.json"
		}
		if err := w.WriteHeader(h); err != nil {
			t.Fatal(err)
		}
		if _, err := io.WriteString(w, f.data); err != nil {
			t.Fatal(err)
		}
	}
	if err := w.Close(); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

func TestBackupRejectsInvalidArchives(t *testing.T) {
	dir := t.TempDir()
	s := testService(t, dir)
	old := s.current()
	original := dnsBackup(t, s)
	list := testList(t, "sample", "block.test")
	base := config{UpdateTime: "04:30", Lists: []source{list}, Rules: []rule{}}
	encoded, err := json.Marshal(base)
	if err != nil {
		t.Fatal(err)
	}
	cfg := backupEntry{"config.json", string(encoded), tar.TypeReg}
	blob := backupEntry{list.Digest + ".rules", list.body, tar.TypeReg}
	valid := makeBackup(t, cfg, blob)
	backupPost(t, s, "validate", valid, true)
	for name, data := range map[string][]byte{
		"empty":            nil,
		"partial":          valid[:len(valid)-512],
		"trailing":         append(bytes.Clone(valid), 1),
		"concatenated":     append(bytes.Clone(valid), valid...),
		"missing_config":   makeBackup(t, blob),
		"missing_list":     makeBackup(t, cfg),
		"duplicate_config": makeBackup(t, cfg, cfg, blob),
		"duplicate_list":   makeBackup(t, cfg, blob, blob),
		"unknown":          makeBackup(t, cfg, blob, backupEntry{"exemptions.json", "[]", tar.TypeReg}),
		"traversal":        makeBackup(t, backupEntry{"../config.json", cfg.data, tar.TypeReg}, blob),
		"absolute":         makeBackup(t, backupEntry{"/config.json", cfg.data, tar.TypeReg}, blob),
		"symlink":          makeBackup(t, cfg, backupEntry{blob.name, "", tar.TypeSymlink}),
		"hardlink":         makeBackup(t, cfg, backupEntry{blob.name, "", tar.TypeLink}),
		"digest":           makeBackup(t, cfg, backupEntry{blob.name, "0.0.0.0 changed.test\n", tar.TypeReg}),
		"orphan":           makeBackup(t, cfg, blob, backupEntry{digest("0.0.0.0 other.test\n") + ".rules", "0.0.0.0 other.test\n", tar.TypeReg}),
		"oversize":         makeBackup(t, backupEntry{"config.json", strings.Repeat(" ", (3<<20)+1), tar.TypeReg}),
	} {
		t.Run(name, func(t *testing.T) {
			backupPost(t, s, "validate", data, false)
			backupPost(t, s, "restore", data, false)
		})
	}
	for _, invalid := range []string{
		strings.Replace(cfg.data, "04:30", "27:00", 1),
		strings.Replace(cfg.data, `"url":""`, `"url":"http://127.0.0.1/"`, 1),
		strings.Replace(cfg.data, `"count":1`, `"count":5`, 1),
		strings.Replace(cfg.data, `"name":"sample"`, `"name":"bad\nname"`, 1),
		strings.Replace(cfg.data, `"id":"sample"`, `"id":"../unsafe"`, 1),
		strings.Replace(cfg.data, `"rules":[]`, `"rules":[{"id":"a","domain":"bad..test","upstreams":["1.1.1.1"],"enabled":true,"subdomains":false}]`, 1),
		strings.Replace(cfg.data, `"rules":[]`, `"rules":[`+strings.Repeat("{},", 50000)+`{}]`, 1),
		strings.Replace(cfg.data, `"enabled":false`, `"enabled":false,"enabled":true`, 1),
		strings.Replace(cfg.data, `"enabled":false`, `"enabled":false,"unknown":true`, 1),
		cfg.data + " {}",
	} {
		backupPost(t, s, "restore", makeBackup(t, backupEntry{"config.json", invalid, tar.TypeReg}, blob), false)
	}
	if s.current() != old || !bytes.Equal(original, dnsBackup(t, testService(t, dir))) {
		t.Fatal("invalid archive modified active or persisted configuration")
	}
}

func TestRestoreSupersedesPendingRefresh(t *testing.T) {
	s := testService(t, t.TempDir())
	s.fetch = func(context.Context, string, int64) (string, error) { return "before.test", nil }
	request(t, s.control(), "POST", apiRoot+"/lists", `{"name":"u","url":"https://example.com/list"}`, 200)
	backup := dnsBackup(t, s)
	started, release := make(chan struct{}), make(chan struct{})
	unblock := sync.OnceFunc(func() { close(release) })
	defer unblock()
	s.fetch = func(context.Context, string, int64) (string, error) {
		close(started)
		<-release
		return "stale.test", nil
	}
	done := make(chan error, 1)
	go func() { done <- s.refresh(t.Context(), "", false) }()
	<-started
	backupPost(t, s, "restore", backup, true)
	unblock()
	if err := <-done; !errors.Is(err, errListChanged) || !bytes.Equal(backup, dnsBackup(t, s)) {
		t.Fatalf("stale refresh overwrote restored lists: %v", err)
	}
}

func TestBackupUnfetchedAndStoredLists(t *testing.T) {
	s := testService(t, t.TempDir())
	lists := defaults()
	body, count, err := normalize("! Title: AdGuard DNS filter\n-partial.example\n||tracker.test^\n", adguardURL)
	if err != nil {
		t.Fatal(err)
	}
	lists[0].body, lists[0].Count, lists[0].Digest = body, count, digest(body)
	if err := s.change(func(cfg *config) error {
		cfg.Lists = lists
		return nil
	}, false); err != nil {
		t.Fatal(err)
	}
	data := dnsBackup(t, s)
	dest := testService(t, t.TempDir())
	backupPost(t, dest, "restore", data, true)
	if !reflect.DeepEqual(dest.current().cfg.Lists, lists) {
		t.Fatal("normalized AdGuard patterns or pending source changed")
	}
	invalid := "<html>error</html>\n"
	badLists := defaults()
	badLists[0].Digest, badLists[0].Count, badLists[0].Enabled = digest(invalid), 1, false
	cfg, err := json.Marshal(config{UpdateTime: "04:30", Lists: badLists, Rules: []rule{}})
	if err != nil {
		t.Fatal(err)
	}
	bad := makeBackup(t, backupEntry{"config.json", string(cfg), tar.TypeReg},
		backupEntry{digest(invalid) + ".rules", invalid, tar.TypeReg})
	backupPost(t, dest, "restore", bad, false)
	if !bytes.Equal(data, dnsBackup(t, dest)) {
		t.Fatal("accepted invalid contents of disabled list with matching digest")
	}
}

func TestBackupWriteFailure(t *testing.T) {
	src := testService(t, t.TempDir())
	request(t, src.control(), "POST", apiRoot+"/lists", `{"name":"new","text":"block.test"}`, 200)
	dst := testService(t, t.TempDir())
	old := dst.current()
	// Force the config rename to fail after the blob has been staged.
	dst.dir = t.TempDir()
	if err := os.Mkdir(filepath.Join(dst.dir, "config.json"), 0700); err != nil {
		t.Fatal(err)
	}
	backupPost(t, dst, "restore", dnsBackup(t, src), false)
	files, err := os.ReadDir(dst.dir)
	if err != nil || len(files) != 1 || files[0].Name() != "config.json" || dst.current() != old || dst.restored.Load() != 0 {
		t.Fatalf("failed commit left a new generation or staged files: %v, %v", files, err)
	}
}
