package main

import (
	"context"
	"errors"
	"net/http"
	"os"
	"path/filepath"
	"syscall"
	"time"
)

var errRecoveryPending = errors.New("откат не завершён. Изменения заблокированы до перезапуска службы web и завершения отката")

var restoreStateDir = controlDir("/restore", "/vol/web_data/restore")

const restoreMarker = ".restore-in-progress"

// Keep serving reads, but never let a later recovery silently discard writes
// or let the collector prune history using a partially restored client list.
func (s *webServer) pauseForRecovery() error {
	s.recoveryPending = true
	return errRecoveryPending
}

// Both containers lock the shared directory inode without writing to that
// directory. The marker keeps polling paused if web exits during a restore.
func tryRestoreLock(dir string, mode int) (*os.File, error) {
	d, err := os.Open(dir)
	if err != nil {
		return nil, err
	}
	if err := syscall.Flock(int(d.Fd()), mode|syscall.LOCK_NB); err != nil {
		d.Close()
		return nil, err
	}
	return d, nil
}

func lockRestore(ctx context.Context, dir string) (*os.File, error) {
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	tick := time.NewTicker(25 * time.Millisecond)
	defer tick.Stop()
	for ctx.Err() == nil {
		lock, err := tryRestoreLock(dir, syscall.LOCK_EX)
		if !errors.Is(err, syscall.EWOULDBLOCK) {
			return lock, err
		}
		select {
		case <-ctx.Done():
		case <-tick.C:
		}
	}
	return nil, ctx.Err()
}

func restoreInProgress(dir string) bool {
	_, err := os.Lstat(filepath.Join(dir, restoreMarker))
	return !errors.Is(err, os.ErrNotExist)
}

func (b backupServices) markRestore() error {
	if err := atomicWrite(filepath.Join(b.guardDir, restoreMarker), nil, 0600); err != nil {
		return err
	}
	return syncFolder(b.guardDir)
}

func (b backupServices) clearRestoreMarker() error {
	if err := os.Remove(filepath.Join(b.guardDir, restoreMarker)); err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil
		}
		return err
	}
	return syncFolder(b.guardDir)
}

// Each volume has a single writer. Mirror the guard on the AWG volume
// using the existing private socket, without sharing the rollback archive.
func (b backupServices) nativeBarrier(action string) error {
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, "http://local/backup/"+action, nil)
	if err != nil {
		return err
	}
	res, err := b.agent.Do(req)
	if err != nil {
		return errors.New("нет ответа от службы VPN")
	}
	defer res.Body.Close()
	if res.StatusCode != http.StatusNoContent {
		return errors.New("не удалось согласовать восстановление со службой VPN")
	}
	return nil
}

func (b backupServices) resumeChanges() error {
	if restoreInProgress(b.guardDir) {
		if err := b.nativeBarrier("thaw"); err != nil {
			return err
		}
	}
	return b.clearRestoreMarker()
}

// The previous settings must survive a web process crash between updates
// to the DNS and AWG sockets. Only a fully synced archive becomes pending.
func (b backupServices) journal(accounts bool) string {
	name := ".restore-pending.tar"
	if accounts {
		name = ".restore-accounts-pending.tar"
	}
	return filepath.Join(b.dir, name)
}

func syncFolder(dir string) error {
	f, err := os.Open(dir)
	if err != nil {
		return err
	}
	defer f.Close()
	return f.Sync()
}

func (b backupServices) pendingRestore() bool {
	for _, include := range []bool{false, true} {
		if _, err := os.Lstat(b.journal(include)); !os.IsNotExist(err) {
			return true
		}
	}
	return false
}

func (b backupServices) beginRestore(a *configArchive, accounts bool) error {
	if b.pendingRestore() {
		return errRecoveryPending
	}
	if err := b.markRestore(); err != nil {
		return err
	}
	f, err := os.CreateTemp(b.dir, ".rollback-*")
	if err != nil {
		return err
	}
	defer os.Remove(f.Name())
	if err = a.writeTo(f); err == nil {
		err = f.Sync()
	}
	if err = errors.Join(err, f.Close()); err != nil {
		return err
	}
	if err = os.Rename(f.Name(), b.journal(accounts)); err != nil {
		return err
	}
	return syncFolder(b.dir)
}

func (b backupServices) finishRestore(accounts bool) error {
	if err := os.Remove(b.journal(accounts)); err != nil {
		return err
	}
	return syncFolder(b.dir)
}

// Recover before serving HTTP. Keep the collector paused until all components
// and their rollback journal agree again.
func (b backupServices) recover(s *webServer) error {
	guard, err := lockRestore(context.Background(), b.guardDir)
	if err != nil {
		return err
	}
	defer guard.Close()
	if b.pendingRestore() {
		if err := b.markRestore(); err != nil {
			return err
		}
		if err := b.nativeBarrier("freeze"); err != nil {
			return err
		}
	}
	for _, include := range []bool{false, true} {
		path := b.journal(include)
		stat, err := os.Lstat(path)
		if os.IsNotExist(err) {
			continue
		}
		if err != nil || !stat.Mode().IsRegular() || stat.Mode().Perm() != 0600 {
			return errArchive
		}
		f, err := os.Open(path)
		if err != nil {
			return err
		}
		defer f.Close()
		a, err := newConfigArchive(b.dir)
		if err != nil {
			return err
		}
		defer a.close()
		if err = a.readFrom(f); err != nil {
			return err
		}
		ctx, cancel := context.WithTimeout(context.Background(), 3*time.Minute)
		defer cancel()
		_, book, err := b.validate(ctx, a)
		if err != nil {
			return err
		}
		if err = sendBackup(ctx, b.dns, "restore", a.dns, false, false, nil); err != nil {
			return err
		}
		if err = sendBackup(ctx, b.agent, "restore", a.vpn, true, false, &vpnSummary{}); err != nil {
			return err
		}
		if include {
			if err = s.replaceAccounts(book, true); err != nil {
				return err
			}
		}
		if err = b.finishRestore(include); err != nil {
			return err
		}
	}
	// The process may have exited after committing but before cleanup.
	if err := discardStagedBootstrap(s.authDir); err != nil {
		return err
	}
	return b.resumeChanges()
}
