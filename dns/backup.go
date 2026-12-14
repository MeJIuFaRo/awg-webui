package main

import (
	"archive/tar"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"slices"
	"strings"
)

const (
	maxBackupBytes = 70 << 20
	maxConfigBytes = 3 << 20
)

var errBackup = errors.New("архив DNS повреждён или превышает допустимый размер")

// Published snapshots own their immutable list bodies. A concurrent refresh
// may remove the backing files without affecting this stream.
func (s *service) exportBackup(w http.ResponseWriter, _ *http.Request) {
	cfg := s.current().cfg
	data, err := json.Marshal(cfg)
	if err != nil || len(data) > maxConfigBytes {
		reject(w, errBackup)
		return
	}
	w.Header().Set("Content-Type", "application/x-tar")
	w.Header().Set("Cache-Control", "no-store")
	tw := tar.NewWriter(w)
	header := func(name string, size int) error {
		return tw.WriteHeader(&tar.Header{
			Name: name, Typeflag: tar.TypeReg, Mode: 0600, Size: int64(size), Format: tar.FormatUSTAR,
		})
	}
	if header("config.json", len(data)) != nil {
		return
	}
	if _, err := tw.Write(data); err != nil {
		return
	}
	sent := make(map[string]bool)
	buf := make([]byte, 32<<10)
	for _, l := range cfg.Lists {
		if l.Digest == "" || sent[l.Digest] {
			continue
		}
		sent[l.Digest] = true
		if header(l.Digest+".rules", len(l.body)) != nil {
			return
		}
		// Avoid converting an entire list to []byte in strings.Reader.WriteTo.
		reader := io.LimitReader(strings.NewReader(l.body), int64(len(l.body)))
		if _, err := io.CopyBuffer(tw, reader, buf); err != nil {
			return
		}
	}
	_ = tw.Close()
}

func (s *service) receiveBackup(w http.ResponseWriter, r *http.Request) {
	// Bound simultaneous allocations for incoming blobs and filter engines.
	if !s.backupMu.TryLock() {
		respond(w, http.StatusConflict, map[string]string{"error": "проверка или восстановление DNS уже выполняется"})
		return
	}
	defer s.backupMu.Unlock()
	if r.ContentLength > maxBackupBytes {
		reject(w, errBackup)
		return
	}
	cfg, err := readBackup(r.Body, s.current().cfg.Lists)
	if err == nil {
		err = s.prepareBackup(r.Context(), cfg, r.URL.Path == "/backup/restore")
	}
	if err != nil {
		reject(w, err)
		return
	}
	respond(w, http.StatusOK, map[string]bool{"ok": true})
}

func readBackup(r io.Reader, existing []source) (config, error) {
	var cfg config
	known := make(map[string]string)
	for _, l := range existing {
		known[l.Digest] = l.body
	}
	input := &io.LimitedReader{R: r, N: maxBackupBytes + 1}
	tr := tar.NewReader(input)
	blobs := make(map[string]string)
	var total int64
	expected := int64(1024) // two mandatory end blocks
	for {
		h, err := tr.Next()
		if err == io.EOF {
			break
		}
		if err != nil || h.Format != tar.FormatUSTAR || h.Typeflag != tar.TypeReg || h.Linkname != "" || h.Size <= 0 {
			return config{}, errBackup
		}
		if h.Name == "config.json" {
			if cfg.Lists != nil || h.Size > maxConfigBytes {
				return config{}, errBackup
			}
			data := make([]byte, h.Size)
			if _, err := io.ReadFull(tr, data); err != nil {
				return config{}, errBackup
			}
			cfg, err = decodeBackupConfig(data)
			if err != nil {
				return config{}, err
			}
		} else {
			hash, ok := strings.CutSuffix(h.Name, ".rules")
			if !ok || !hashID.MatchString(hash) || blobs[hash] != "" || len(blobs) >= 32 ||
				h.Size > maxSourceBytes || total+h.Size > maxTotalBytes {
				return config{}, errBackup
			}
			total += h.Size
			// Reuse existing content only after verifying the complete input.
			body := known[hash]
			sum := sha256.New()
			var writer io.Writer = sum
			var b strings.Builder
			if body == "" {
				b.Grow(int(h.Size))
				writer = io.MultiWriter(sum, &b)
			}
			if n, err := io.Copy(writer, tr); err != nil || n != h.Size || hex.EncodeToString(sum.Sum(nil)) != hash {
				return config{}, errors.New("контрольная сумма списка DNS не совпадает")
			}
			if body == "" {
				body = b.String()
			}
			blobs[hash] = body
		}
		expected += 512 + (h.Size+511)/512*512
	}
	// archive/tar accepts an absent footer and hides extension records.
	// Require exactly the regular entries above, then only zero-filled padding.
	if cfg.Lists == nil || maxBackupBytes+1-input.N != expected {
		return config{}, errBackup
	}
	for {
		var padding [512]byte
		_, err := io.ReadFull(input, padding[:])
		if err == io.EOF {
			break
		}
		if err != nil || padding != [512]byte{} {
			return config{}, errBackup
		}
	}
	if err := attachBackupLists(cfg.Lists, blobs); err != nil {
		return config{}, err
	}
	return cfg, nil
}

func (s *service) prepareBackup(ctx context.Context, cfg config, restore bool) error {
	s.mutate.Lock()
	defer s.mutate.Unlock()
	old := s.current()
	next := &snapshot{cfg: cfg, cache: &cache{}, engine: old.engine}
	var err error
	if !slices.Equal(cfg.Lists, old.cfg.Lists) {
		next.engine, err = compileLists(cfg.Lists)
		if err != nil {
			return err
		}
	}
	next.router, err = newRouter(s.bootstrap, cfg.Rules)
	if err != nil {
		return err
	}
	// Normalized upstreams and escaped JSON strings can take more space than
	// the input. The persisted configuration must still be exportable.
	data, err := json.Marshal(cfg)
	if err != nil || len(data) > maxConfigBytes {
		next.router.close()
		return errBackup
	}
	if !restore {
		next.router.close()
		return ctx.Err()
	}
	// Content-addressed blobs cannot overwrite different live data. The
	// config rename is the sole commit point, as in ordinary mutations.
	if err := s.commitBackup(ctx, data, cfg.Lists); err != nil {
		next.router.close()
		s.prune(old.cfg.Lists)
		return err
	}
	s.mu.Lock()
	s.restored.Add(1)
	s.active = next
	s.mu.Unlock()
	go old.router.close()
	s.prune(cfg.Lists)
	return nil
}

func (s *service) commitBackup(ctx context.Context, data []byte, lists []source) error {
	written := make(map[string]bool)
	for _, l := range lists {
		if l.Digest == "" || written[l.Digest] {
			continue
		}
		if ctx.Err() != nil || writeFile(s.dir, l.Digest+".rules", l.body) != nil {
			return errors.New("не удалось восстановить список DNS")
		}
		written[l.Digest] = true
	}
	if ctx.Err() != nil || writeFile(s.dir, "config.json", string(data)) != nil {
		return errors.New("не удалось восстановить настройки DNS")
	}
	return nil
}
