package main

import (
	"archive/tar"
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"maps"
	"os"
	"regexp"
	"strings"
	"time"
)

const (
	maxArchiveBytes = 112 << 20
	maxVPNBytes     = 36 << 20
	maxDNSBytes     = 70 << 20
	maxAccountBytes = 4 << 20
	archiveFormat   = "awg-webui-config-v1"
)

var (
	errArchive = errors.New("повреждён или не поддерживается архив AWG WebUI")
	dnsMember  = regexp.MustCompile(`^(config\.json|[0-9a-f]{64}\.rules)$`)
)

type archiveInfo struct {
	Format  string            `json:"format"`
	Created time.Time         `json:"created"`
	Digests map[string]string `json:"sha256"`
}

type configArchive struct {
	vpn, dns *os.File
	accounts []byte
	created  time.Time
}

// A transfer needs seekable streams, not a second copy of all DNS lists in
// memory. Unlink temporary files immediately, even before receiving secrets.
func tempStream(dir string) (*os.File, error) {
	f, err := os.CreateTemp(dir, ".transfer-*")
	if err != nil {
		return nil, err
	}
	if err = os.Remove(f.Name()); err != nil {
		f.Close()
		return nil, err
	}
	return f, nil
}

func newConfigArchive(dir string) (*configArchive, error) {
	vpn, err := tempStream(dir)
	if err != nil {
		return nil, err
	}
	dns, err := tempStream(dir)
	if err != nil {
		vpn.Close()
		return nil, err
	}
	return &configArchive{vpn: vpn, dns: dns, created: time.Now().UTC().Truncate(time.Second)}, nil
}

func (a *configArchive) close() { a.vpn.Close(); a.dns.Close() }

func writeMember(tw *tar.Writer, name string, size int64, src io.Reader, hashes map[string]string) error {
	if err := tw.WriteHeader(&tar.Header{Name: name, Typeflag: tar.TypeReg, Mode: 0600, Size: size, Format: tar.FormatUSTAR}); err != nil {
		return err
	}
	return copyMember(tw, name, size, src, hashes)
}

func copyMember(dst io.Writer, name string, size int64, src io.Reader, hashes map[string]string) error {
	hash := sha256.New()
	if _, err := io.CopyN(io.MultiWriter(dst, hash), src, size); err != nil {
		return err
	}
	hashes[name] = hex.EncodeToString(hash.Sum(nil))
	return nil
}

func (a *configArchive) writeTo(dst io.Writer) error {
	tw := tar.NewWriter(dst)
	hashes := map[string]string{}
	info, err := a.vpn.Stat()
	if err != nil || info.Size() <= 0 || info.Size() > maxVPNBytes || len(a.accounts) == 0 || len(a.accounts) > maxAccountBytes {
		return errArchive
	}
	if err = writeMember(tw, "vpn.json", info.Size(), io.NewSectionReader(a.vpn, 0, info.Size()), hashes); err != nil {
		return err
	}
	if err = writeMember(tw, "accounts.json", int64(len(a.accounts)), bytes.NewReader(a.accounts), hashes); err != nil {
		return err
	}
	reader := tar.NewReader(io.NewSectionReader(a.dns, 0, maxDNSBytes))
	for {
		header, err := reader.Next()
		if err == io.EOF {
			break
		}
		if err != nil || header.Typeflag != tar.TypeReg || !dnsMember.MatchString(header.Name) {
			return errArchive
		}
		name := "dns/" + header.Name
		if _, ok := hashes[name]; ok {
			return errArchive
		}
		if err = writeMember(tw, name, header.Size, reader, hashes); err != nil {
			return err
		}
	}
	if hashes["dns/config.json"] == "" {
		return errArchive
	}
	raw, err := json.Marshal(archiveInfo{archiveFormat, a.created, hashes})
	if err != nil {
		return err
	}
	if err = writeMember(tw, "manifest.json", int64(len(raw)), bytes.NewReader(raw), hashes); err != nil {
		return err
	}
	return tw.Close()
}

// Accept only regular, flat USTAR members with known names and bounded
// sizes. No archive path is ever passed to the filesystem.
func (a *configArchive) readFrom(src io.Reader) error {
	input := &io.LimitedReader{R: src, N: maxArchiveBytes + 1}
	r := tar.NewReader(input)
	dns := tar.NewWriter(a.dns)
	hashes := map[string]string{}
	seen := map[string]bool{}
	var manifest archiveInfo
	var dnsBytes int64
	expected := int64(1024)
	for {
		h, err := r.Next()
		if err == io.EOF {
			// Reject omitted end blocks and extension records hidden by archive/tar.
			if maxArchiveBytes+1-input.N != expected {
				return errArchive
			}
			break
		}
		if err != nil || h.Typeflag != tar.TypeReg || h.Format != tar.FormatUSTAR || h.Linkname != "" || h.Size < 0 || seen[h.Name] || len(seen) >= 36 {
			return errArchive
		}
		expected += 512 + ((h.Size+511)/512)*512
		seen[h.Name] = true
		switch h.Name {
		case "manifest.json":
			if h.Size > 8192 {
				return errArchive
			}
			dec := json.NewDecoder(r)
			dec.DisallowUnknownFields()
			if dec.Decode(&manifest) != nil || dec.Decode(new(any)) != io.EOF {
				return errArchive
			}
		case "vpn.json":
			if h.Size <= 0 || h.Size > maxVPNBytes {
				return errArchive
			}
			if err = copyMember(a.vpn, h.Name, h.Size, r, hashes); err != nil {
				return errArchive
			}
		case "accounts.json":
			if h.Size <= 0 || h.Size > maxAccountBytes {
				return errArchive
			}
			var out bytes.Buffer
			if err = copyMember(&out, h.Name, h.Size, r, hashes); err != nil {
				return errArchive
			}
			a.accounts = out.Bytes()
		default:
			name, ok := strings.CutPrefix(h.Name, "dns/")
			if !ok || !dnsMember.MatchString(name) || h.Size > 32<<20 {
				return errArchive
			}
			dnsBytes += h.Size
			if dnsBytes > 67<<20 {
				return errArchive
			}
			if err = writeMember(dns, name, h.Size, r, hashes); err != nil {
				return errArchive
			}
			hashes[h.Name] = hashes[name]
			delete(hashes, name)
		}
	}
	if !seen["vpn.json"] || !seen["accounts.json"] || !seen["dns/config.json"] || !seen["manifest.json"] || manifest.Format != archiveFormat || manifest.Created.IsZero() || !maps.Equal(hashes, manifest.Digests) {
		return errArchive
	}
	// Reject additional archives and junk after the end marker.
	var buf [4096]byte
	for {
		n, err := input.Read(buf[:])
		for _, b := range buf[:n] {
			if b != 0 {
				return errArchive
			}
		}
		if err == io.EOF {
			break
		}
		if err != nil {
			return errArchive
		}
	}
	if input.N <= 0 || (maxArchiveBytes+1-input.N)%512 != 0 {
		return errArchive
	}
	a.created = manifest.Created
	return dns.Close()
}
