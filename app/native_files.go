package main

import (
	"bytes"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"net/netip"
	"regexp"
	"slices"
	"strings"
	"unicode"
	"unicode/utf8"
)

type nativeSection struct {
	index int
	ip    netip.Addr
	text  string
}

// Only this projection is exposed to Amnezia. The agent still builds its
// actual syncconf input from SQLite, with the original keys and policies.
func nativeLayout(c config, peers []peer) (string, []nativeSection) {
	var header strings.Builder
	fmt.Fprintf(&header, "[Interface]\nAddress = %s\nListenPort = %d\n", c.Subnet, c.Port)
	for _, field := range common {
		if v := c.Params[field.name]; v != "" {
			fmt.Fprintf(&header, "%s = %s\n", field.name, v)
		}
	}
	if v := c.Params["HeaderProtectionKey"]; v != "" {
		fmt.Fprintf(&header, "HeaderProtectionKey = %s\n", v)
	}
	for i := 1; i <= 5; i++ {
		if v := c.Params[fmt.Sprintf("I%d", i)]; v != "" {
			fmt.Fprintf(&header, "# I%d = %s\n", i, v)
		}
	}

	sections := make([]nativeSection, len(peers))
	for i, p := range peers {
		ip, _ := netip.ParseAddr(p.IP)
		sections[i] = nativeSection{index: i, ip: ip}
	}
	slices.SortFunc(sections, func(a, b nativeSection) int { return a.ip.Compare(b.ip) })

	// The app rewrites a whole file when revoking a peer. Without the
	// snapshot marker an old copy might silently revoke a newly added peer.
	h := sha256.New()
	fmt.Fprintf(h, "%q\n%s", c.Host, header.String())
	subnet, _ := netip.ParsePrefix(c.Subnet)
	free := subnet.Addr().Next()
	for i := range sections {
		s := &sections[i]
		p := peers[s.index]
		s.text = fmt.Sprintf("[Peer]\nPublicKey = %s\nAllowedIPs = %s/32\n\n", p.Public, p.IP)
		fmt.Fprintf(h, "%q %q %t %t %t\n%s", p.ID, p.Name, p.Enabled, p.Filter, p.Warp, s.text)
		if free.Is4() && free == s.ip {
			free = free.Next()
			// Amnezia skips .255 and .0 even on networks larger than /24.
			for free.Is4() && (free.As4()[3] == 255 || free.As4()[3] == 0) {
				free = free.Next()
			}
		}
	}
	fmt.Fprintf(&header, "# Snapshot = %x\n\n", h.Sum(nil))
	if len(sections) > 0 {
		last := &sections[len(sections)-1]
		if free.Is4() && free.Less(last.ip) && subnet.Contains(free.Next()) {
			// The mobile client increments the last address found by grep.
			// This comment belongs to the last section when it is revoked.
			last.text += fmt.Sprintf("# Next client after AllowedIPs = %s\n", free.Prev())
		}
	}
	return header.String(), sections
}

func nativeConfig(c config, peers []peer) []byte {
	header, sections := nativeLayout(c, peers)
	var b bytes.Buffer
	b.WriteString(header)
	for _, s := range sections {
		b.WriteString(s.text)
	}
	return b.Bytes()
}

var nativeAppend = regexp.MustCompile(`\A\[Peer\]\nPublicKey = ([A-Za-z0-9+/]{43}=)\nPresharedKey = ([A-Za-z0-9+/]{43}=)\nAllowedIPs = ([0-9.]{7,15})/32\n\n\z`)

// Existing sections must match byte for byte, except that one entire
// section may be missing. Only a new final section is parsed as input.
func nativeChange(c config, peers []peer, psk string, raw []byte) ([]peer, peer, bool, error) {
	header, sections := nativeLayout(c, peers)
	rest, ok := strings.CutPrefix(string(raw), header)
	if !ok {
		return nil, peer{}, false, errors.New("stale or modified native interface")
	}
	missing := -1
	for _, s := range sections {
		if tail, found := strings.CutPrefix(rest, s.text); found {
			rest = tail
		} else if missing < 0 {
			missing = s.index
		} else {
			return nil, peer{}, false, errors.New("multiple native peer changes")
		}
	}
	if missing >= 0 {
		if rest != "" {
			return nil, peer{}, false, errors.New("modified native peer")
		}
		next := slices.Delete(slices.Clone(peers), missing, missing+1)
		return next, peers[missing], true, nil
	}
	if rest == "" {
		return peers, peer{}, false, nil
	}

	m := nativeAppend.FindStringSubmatch(rest)
	if m == nil || m[2] != psk || !validClientKeys("", m[1], psk, true) {
		return nil, peer{}, false, errors.New("invalid native client keys or section")
	}
	subnet, err := netip.ParsePrefix(c.Subnet)
	ip, parseErr := netip.ParseAddr(m[3])
	if err != nil || parseErr != nil || !ip.Is4() || !subnet.Contains(ip) || ip == subnet.Addr() || !subnet.Contains(ip.Next()) {
		return nil, peer{}, false, errors.New("invalid native client address")
	}
	for _, existing := range peers {
		if existing.IP == m[3] || existing.Public == m[1] {
			return nil, peer{}, false, errors.New("native client address or public key in use")
		}
	}
	p := peer{
		ID: token(), Name: newNativeNames(peers).reserve("Amnezia "+m[3], ""), IP: m[3],
		Enabled: true, Filter: true, Warp: true, Public: m[1], PSK: psk, ExternalKey: true,
	}
	return append(slices.Clone(peers), p), p, false, nil
}

func nativeTable(peers []peer) []byte {
	if len(peers) == 0 {
		// Avoid triggering a migration upload on every read of an empty table.
		return []byte("[\n]\n")
	}
	rows := make([]object, len(peers))
	for i, p := range peers {
		// Amnezia preserves unknown row fields when writing the whole table.
		// Remember which names it read so unchanged rows cannot undo web edits.
		rows[i] = object{"clientId": p.Public, "awgOriginalName": p.Name, "userData": object{"clientName": p.Name}}
	}
	raw, _ := json.Marshal(rows)
	return raw
}

// Only clientName is writable. The app may echo its own creation timestamp
// and the transient fields populated from "awg show all".
func nativeClientName(raw json.RawMessage) (string, bool, error) {
	var data map[string]json.RawMessage
	if err := json.Unmarshal(raw, &data); err != nil {
		return "", false, err
	}
	var name string
	fields := map[string]any{"clientName": &name}
	for _, key := range []string{"creationDate", "latestHandshake", "dataReceived", "dataSent", "allowed_ips"} {
		if _, ok := data[key]; ok {
			fields[key] = new(json.RawMessage)
		}
	}
	// Reuse the strict object decoder to reject duplicates and unknown keys.
	if err := decodeAccountBackupObject(raw, fields); err != nil {
		return "", false, err
	}
	if !validName(name) {
		return "", false, errors.New("invalid native client name")
	}
	// On first use AmneziaVPN sends "Admin [<OS>]" with a creation date.
	// clientsTable contains no SSH authorization information.
	var created string
	admin := strings.HasPrefix(name, "Admin [") && len(name) > len("Admin []") && strings.HasSuffix(name, "]") &&
		json.Unmarshal(data["creationDate"], &created) == nil && created != ""
	return name, admin, nil
}

// A single clientsTable upload may contain several edits since the last
// synchronization. Validate every row before returning any changes.
func nativeRenames(peers []peer, raw []byte) ([]peer, error) {
	var rows []json.RawMessage
	if !utf8.Valid(raw) || json.Unmarshal(raw, &rows) != nil || rows == nil || len(rows) != len(peers) {
		return nil, errors.New("stale or invalid native clients table")
	}
	remaining := make(map[string]int, len(peers))
	for i, p := range peers {
		remaining[p.Public] = i
	}
	requested := make([]struct {
		name  string
		admin bool
	}, len(peers))
	count := 0
	for _, row := range rows {
		var id, originalName string
		var data json.RawMessage
		if err := decodeAccountBackupObject(row, map[string]any{"clientId": &id, "userData": &data, "awgOriginalName": &originalName}, "awgOriginalName"); err != nil {
			return nil, errors.New("invalid native client record")
		}
		i, ok := remaining[id]
		if !ok {
			return nil, errors.New("unknown or repeated native client")
		}
		delete(remaining, id)
		name, admin, err := nativeClientName(data)
		if err != nil {
			return nil, errors.New("invalid native client data")
		}
		if name == peers[i].Name || name == originalName {
			continue
		}
		if strings.IndexFunc(name, unicode.IsControl) != -1 {
			return nil, errors.New("invalid native client name")
		}
		requested[i].name = strings.TrimSpace(name)
		requested[i].admin = admin && peers[i].ExternalKey && strings.HasPrefix(peers[i].Name, "Amnezia "+peers[i].IP)
		count++
	}
	if count == 0 {
		return nil, nil
	}
	// Storage order makes duplicate resolution independent of the UI sort.
	names := newNativeNames(peers)
	changes := make([]peer, 0, count)
	for i, update := range requested {
		if update.name == "" {
			continue
		}
		p := peers[i]
		if next := names.reserve(update.name, p.Name); next != p.Name {
			p.Name = next
			p.AdminProfile = p.AdminProfile || update.admin
			changes = append(changes, p)
		}
	}
	return changes, nil
}

type nativeSuffix struct {
	stem  string
	width int
}

type nativeNames struct {
	used map[string]bool
	next map[nativeSuffix]int
}

// Keep every old name reserved throughout the batch. SQLite checks UNIQUE
// after each UPDATE, including when two clients request each other's names.
func newNativeNames(peers []peer) nativeNames {
	names := nativeNames{make(map[string]bool, len(peers)), make(map[nativeSuffix]int)}
	for _, p := range peers {
		names.used[foldedAccountName(p.Name)] = true
	}
	return names
}

func (names nativeNames) reserve(name, current string) string {
	key := foldedAccountName(name)
	if !names.used[key] || strings.EqualFold(name, current) {
		names.used[key] = true
		return name
	}
	// Resume at the next suffix for each truncated stem and digit width.
	// Even a full table of identical 64-rune names only scans each suffix once.
	base := []rune(name)
	for n := 2; ; n++ {
		suffix := fmt.Sprintf(" (%d)", n)
		stem := string(base[:min(len(base), 64-len(suffix))])
		group := nativeSuffix{foldedAccountName(stem), len(suffix)}
		if next := names.next[group]; next > n {
			n = next - 1
			continue
		}
		names.next[group] = n + 1
		key = group.stem + suffix
		if !names.used[key] || strings.EqualFold(stem+suffix, current) {
			names.used[key] = true
			return stem + suffix
		}
	}
}
