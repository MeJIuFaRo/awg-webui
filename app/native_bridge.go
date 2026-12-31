package main

import (
	"bytes"
	"context"
	"encoding/base64"
	"errors"
	"io"
	"log"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"syscall"
	"time"
)

// The stock client uses the host's SSH daemon and docker cp. Its working
// files are a projection, never the source of the server key or firewall
// policy. Only the local VPN agent commits changes, under agent.mu.
const nativeRoot = "/vol/awg_data/native"
const nativeFileLimit = 48 << 20

type nativeBridge struct {
	dir       string
	psk       string
	tableInfo os.FileInfo
	dirty     bool
}

func newNativeBridge(root string) (*nativeBridge, error) {
	dir := filepath.Join(root, "amnezia", "awg")
	for _, path := range []string{root, filepath.Join(root, "amnezia"), dir, filepath.Join(root, "tmp")} {
		if err := os.Mkdir(path, 0700); err != nil && !os.IsExist(err) {
			return nil, err
		}
		info, err := os.Lstat(path)
		if err != nil || !info.IsDir() {
			return nil, errors.New("invalid Amnezia working directory")
		}
		if err := os.Chmod(path, 0700); err != nil {
			return nil, err
		}
	}
	return &nativeBridge{dir: dir}, nil
}

func (n *nativeBridge) read(name string) ([]byte, error) {
	f, err := os.OpenFile(filepath.Join(n.dir, name), os.O_RDONLY|syscall.O_NOFOLLOW|syscall.O_NONBLOCK, 0)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	info, err := f.Stat()
	if err != nil || !info.Mode().IsRegular() || info.Size() > nativeFileLimit {
		return nil, errors.New("invalid Amnezia file")
	}
	raw, err := io.ReadAll(io.LimitReader(f, nativeFileLimit+1))
	if err != nil || len(raw) > nativeFileLimit {
		return nil, errors.New("cannot read Amnezia file")
	}
	return raw, nil
}

func (n *nativeBridge) publish(c config, public string, peers []peer, rotatePSK bool) error {
	n.dirty = true
	if n.psk == "" || rotatePSK {
		n.psk = base64.StdEncoding.EncodeToString(randomBytes(32))
	}
	for _, f := range []struct {
		name string
		data []byte
	}{
		{"wireguard_server_public_key.key", []byte(public + "\n")},
		{"wireguard_psk.key", []byte(n.psk + "\n")},
		{"clientsTable", nativeTable(peers)},
		{"awg0.conf", nativeConfig(c, peers)},
	} {
		if err := writeAuthFile(n.dir, f.name, f.data, false); err != nil {
			return err
		}
	}
	info, err := os.Lstat(filepath.Join(n.dir, "clientsTable"))
	if err != nil {
		return err
	}
	n.tableInfo = info
	n.dirty = false
	return nil
}

func (a *agent) publishNative(peers []peer, rotatePSK bool) {
	if a.native == nil {
		return
	}
	if err := a.native.publish(a.c, a.keys["public"], peers, rotatePSK); err != nil {
		log.Print("WARNING AmneziaVPN file refresh pending")
	}
}

// AmneziaVPN sends renames as a stand-alone clientsTable upload. Ignore
// metadata-only updates and do not race the two uploads preceding revocation.
func (a *agent) readNativeName() {
	n := a.native
	if n == nil || restoreInProgress(n.dir) {
		return
	}
	info, err := os.Lstat(filepath.Join(n.dir, "clientsTable"))
	if !n.dirty && err == nil && n.tableInfo != nil && os.SameFile(info, n.tableInfo) &&
		info.Size() == n.tableInfo.Size() && info.ModTime() == n.tableInfo.ModTime() &&
		info.Sys().(*syscall.Stat_t).Ctim == n.tableInfo.Sys().(*syscall.Stat_t).Ctim {
		return
	}
	peers, err := a.s.all()
	if err != nil {
		return
	}
	if n.dirty || info == nil {
		a.publishNative(peers, false)
		return
	}
	raw, err := n.read("clientsTable")
	if err != nil {
		return
	}
	changes, err := nativeRenames(peers, raw)
	if err != nil {
		// Incomplete docker cp writes and tables for an in-progress revoke
		// must never be treated as deletions or a complete database import.
		return
	}
	if len(changes) == 0 {
		n.tableInfo = info
		return
	}
	conf, err := n.read("awg0.conf")
	if err != nil || !bytes.Equal(conf, nativeConfig(a.c, peers)) {
		return
	}
	if err := a.renameNativeClients(changes); err != nil {
		log.Print("WARNING AmneziaVPN client rename failed")
		return
	}
	if updated, err := a.s.all(); err == nil {
		a.publishNative(updated, false)
	} else {
		n.dirty = true
	}
}

func (a *agent) renameNativeClients(changes []peer) error {
	tx, err := a.s.db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	for _, p := range changes {
		if _, err := tx.Exec("UPDATE clients SET name=? WHERE id=? AND public_key=?", p.Name, p.ID, p.Public); err != nil {
			return err
		}
		if p.AdminProfile {
			if _, err := tx.Exec("UPDATE native_profiles SET admin=1 WHERE id=?", p.ID); err != nil {
				return err
			}
		}
	}
	return tx.Commit()
}

func (a *agent) monitorNative(ctx context.Context, stopped chan<- struct{}) {
	defer close(stopped)
	timer := time.NewTicker(time.Second)
	defer timer.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-timer.C:
			a.mu.Lock()
			a.readNativeName()
			a.mu.Unlock()
		}
	}
}

var nativeTemp = regexp.MustCompile(`^[A-Za-z0-9]{16}\.tmp$`)

// The upstream append operation leaves its temporary copy in the container.
// Remove only a matching upload, never arbitrary files from /tmp.
func cleanupNativeUpload(block []byte) {
	files, _ := os.ReadDir("/tmp")
	for _, f := range files {
		if !nativeTemp.MatchString(f.Name()) || !f.Type().IsRegular() {
			continue
		}
		path := filepath.Join("/tmp", f.Name())
		info, err := f.Info()
		if err != nil || info.Size() != int64(len(block)) {
			continue
		}
		if raw, err := os.ReadFile(path); err == nil && bytes.Equal(raw, block) {
			_ = os.Remove(path)
		}
	}
}

func (a *agent) nativeSync(w http.ResponseWriter, r *http.Request) {
	// Match the exact input supplied to syncconf. A simultaneous panel
	// operation may have replaced the file since awg-quick opened it.
	stripped, err := io.ReadAll(http.MaxBytesReader(w, r.Body, nativeFileLimit))
	if err != nil {
		w.WriteHeader(http.StatusBadRequest)
		return
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	old, err := a.s.all()
	if err != nil || a.native == nil || restoreInProgress(a.native.dir) {
		w.WriteHeader(http.StatusServiceUnavailable)
		return
	}
	raw, err := a.native.read("awg0.conf")
	if err != nil {
		w.WriteHeader(http.StatusBadRequest)
		return
	}
	next, changed, remove, err := nativeChange(a.c, old, a.native.psk, raw)
	// awg-quick strips Address and adds a trailing newline via echo.
	expected := bytes.Replace(raw, []byte("\nAddress = "+a.c.Subnet+"\n"), []byte("\n"), 1)
	if err != nil || changed.ID == "" || changed.Public == a.keys["public"] ||
		!bytes.Equal(bytes.TrimRight(stripped, "\n"), bytes.TrimRight(expected, "\n")) {
		a.publishNative(old, false)
		log.Print("WARNING AmneziaVPN rejected conflicting configuration")
		w.WriteHeader(http.StatusConflict)
		return
	}
	if !remove {
		cleanupNativeUpload(raw[len(nativeConfig(a.c, old)):])
	}
	if err := a.mutate(old, next, changed, remove); err != nil {
		a.publishNative(old, false)
		log.Print("ERROR AmneziaVPN peer change failed")
		w.WriteHeader(http.StatusServiceUnavailable)
		return
	}
	a.publishNative(next, !remove)
	w.WriteHeader(http.StatusNoContent)
}

func syncFromNativeApp() error {
	client := unixClient(sockAgent)
	defer client.CloseIdleConnections()
	client.Timeout = 45 * time.Second
	resp, err := client.Post("http://agent/native-sync", "application/octet-stream", io.LimitReader(os.Stdin, nativeFileLimit+1))
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusNoContent {
		return errors.New("AmneziaVPN synchronization rejected; refresh the client list")
	}
	return nil
}
