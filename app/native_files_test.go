package main

import (
	"bytes"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"testing"
	"unicode/utf8"
)

func nativeFixture() (config, []peer) {
	c := config{
		Subnet: "10.8.1.0/24", Port: 41727,
		Params: map[string]string{"Jc": "4", "I1": "<r 2>", "HeaderProtectionKey": "header", "RandomTrailers": "on"},
	}
	peers := []peer{
		{ID: "laptop", Name: "Ноутбук", IP: "10.8.1.10", Enabled: true},
		{ID: "phone", Name: "Телефон", IP: "10.8.1.2", Enabled: false, Filter: true},
	}
	for i := range peers {
		peers[i].rotate()
	}
	return c, peers
}

func TestNativeConfigProjection(t *testing.T) {
	c, peers := nativeFixture()
	original := slices.Clone(peers)
	got := string(nativeConfig(c, peers))
	if !slices.Equal(peers, original) || got != string(nativeConfig(c, []peer{peers[1], peers[0]})) {
		t.Fatal("projection depends on storage order or mutated its input")
	}
	for _, line := range []string{
		"[Interface]", "Address = 10.8.1.0/24", "ListenPort = 41727", "Jc = 4", "# I1 = <r 2>",
		"HeaderProtectionKey = header", "RandomTrailers = on", "AllowedIPs = 10.8.1.2/32", "AllowedIPs = 10.8.1.10/32",
	} {
		if !strings.Contains(got, line+"\n") {
			t.Errorf("missing %s", line)
		}
	}
	for _, p := range peers {
		if !strings.Contains(got, "PublicKey = "+p.Public+"\n") || strings.Contains(got, p.Private) || strings.Contains(got, p.PSK) {
			t.Fatal("missing public key or exposed private key material")
		}
	}
	if strings.Contains(got, "PrivateKey") || strings.Contains(got, "PresharedKey") ||
		strings.Index(got, peers[1].Public) >= strings.Index(got, peers[0].Public) {
		t.Fatal("unexpected secret fields or address order")
	}
	// Amnezia increments the last IPv4 matched by grep, even in a comment.
	if !strings.Contains(got[strings.LastIndex(got, "[Peer]"):], "# Next client after AllowedIPs = 10.8.1.0\n") {
		t.Fatal("the gap before the first peer is not usable")
	}
	peers[0].IP = "10.8.1.1"
	if strings.Contains(string(nativeConfig(c, peers)), "# Next client") {
		t.Fatal("unexpected hint for a contiguous address pool")
	}
}

func TestNativeChangeAppend(t *testing.T) {
	c, peers := nativeFixture()
	original := slices.Clone(peers)
	before := string(nativeConfig(c, peers))
	_, key := keyPair()
	psk := base64.StdEncoding.EncodeToString(randomBytes(32))
	block := fmt.Sprintf("[Peer]\nPublicKey = %s\nPresharedKey = %s\nAllowedIPs = 10.8.1.1/32\n\n", key, psk)
	next, p, remove, err := nativeChange(c, peers, psk, []byte(before+block))
	if err != nil || remove || p.ID == "" || !validName(p.Name) || p.IP != "10.8.1.1" || p.Public != key ||
		p.PSK != psk || p.Private != "" || !p.ExternalKey || !p.Enabled || !p.Filter || !p.Warp ||
		!slices.Equal(next, append(slices.Clone(original), p)) || !slices.Equal(peers, original) {
		t.Fatalf("unexpected result for a client-managed key: %v", err)
	}
	_, noChange, remove, err := nativeChange(c, peers, "", []byte(before))
	if err != nil || remove || noChange.ID != "" {
		t.Fatalf("unchanged projection rejected: %v", err)
	}
	zero := base64.StdEncoding.EncodeToString(make([]byte, 32))
	for name, raw := range map[string]string{
		"multiple":        before + block + block,
		"command":         before + block + "PostUp = action\n",
		"duplicate field": before + strings.Replace(block, "AllowedIPs", "PublicKey = "+key+"\nAllowedIPs", 1),
		"interface":       strings.Replace(before, "Jc = 4", "Jc = 5", 1) + block,
		"changed peer":    strings.Replace(before, peers[0].Public, key, 1),
		"moved address":   strings.Replace(before, "10.8.1.10/32", "10.8.1.11/32", 1),
		"foreign psk":     before + strings.Replace(block, psk, peers[0].PSK, 1),
		"invalid key":     before + strings.Replace(block, key, strings.Repeat("x", 44), 1),
		"zero key":        before + strings.Replace(block, key, zero, 1),
		"duplicate key":   before + strings.Replace(block, key, peers[1].Public, 1),
		"disabled client": before + strings.Replace(block, "10.8.1.1/", "10.8.1.2/", 1),
		"outside subnet":  before + strings.Replace(block, "10.8.1.1/", "10.8.2.1/", 1),
		"network":         before + strings.Replace(block, "10.8.1.1/", "10.8.1.0/", 1),
		"broadcast":       before + strings.Replace(block, "10.8.1.1/", "10.8.1.255/", 1),
		"wide prefix":     before + strings.Replace(block, "/32", "/24", 1),
		"empty":           "",
	} {
		t.Run(name, func(t *testing.T) {
			if _, _, _, err := nativeChange(c, peers, psk, []byte(raw)); err == nil {
				t.Fatal("unexpectedly accepted change")
			}
		})
	}
	if _, _, _, err := nativeChange(c, peers, "", []byte(before+block)); err == nil {
		t.Fatal("accepted append without a session PSK")
	}
}

func TestNativeChangeRevoke(t *testing.T) {
	c, peers := nativeFixture()
	sections := strings.Split(string(nativeConfig(c, peers)), "[Peer]")
	if len(sections) != 3 {
		t.Fatal("unexpected peer count")
	}
	for i, victim := range peers {
		// The app removes a whole [Peer] section, including trailing comments.
		raw := []byte(sections[0] + "[Peer]" + sections[i+1])
		next, p, remove, err := nativeChange(c, peers, "", raw)
		if err != nil || !remove || p != victim || !slices.Equal(next, []peer{peers[1-i]}) {
			t.Fatalf("could not revoke %s: %v", victim.ID, err)
		}
	}
	if _, _, _, err := nativeChange(c, peers, "", []byte(sections[0])); err == nil {
		t.Fatal("accepted more than one deletion")
	}
	// An old full file can otherwise look like a request to drop the newest client.
	if _, _, _, err := nativeChange(c, peers, "", nativeConfig(c, peers[1:])); err == nil {
		t.Fatal("accepted stale snapshot")
	}
	one := peers[:1]
	header, _, _ := strings.Cut(string(nativeConfig(c, one)), "[Peer]")
	if next, _, remove, err := nativeChange(c, one, "", []byte(header)); err != nil || len(next) != 0 || !remove {
		t.Fatalf("could not revoke last client: %v", err)
	}
}

func TestNativeTableAndRename(t *testing.T) {
	_, peers := nativeFixture()
	if !bytes.Equal(nativeTable(nil), []byte("[\n]\n")) {
		t.Fatal("unexpected Qt empty table encoding")
	}
	raw := nativeTable(peers)
	var rows []struct {
		ID   string            `json:"clientId"`
		Data map[string]string `json:"userData"`
	}
	if err := json.Unmarshal(raw, &rows); err != nil || len(rows) != len(peers) {
		t.Fatalf("invalid table: %v", err)
	}
	for i, p := range peers {
		if rows[i].ID != p.Public || rows[i].Data["clientName"] != p.Name ||
			bytes.Contains(raw, []byte(p.Private)) || bytes.Contains(raw, []byte(p.PSK)) {
			t.Fatal("incorrect client projection")
		}
	}
	if changes, err := nativeRenames(peers, raw); err != nil || len(changes) != 0 {
		t.Fatal("unchanged table should be a no-op")
	}
	slices.Reverse(rows)
	rows[0].Data = map[string]string{
		"clientName": "ноутбук", "creationDate": "Wed Dec 2", "latestHandshake": "20s ago",
		"allowed_ips": "10.8.1.2/32", "dataReceived": "10 KiB", "dataSent": "4 KiB",
	}
	raw, _ = json.Marshal(rows)
	changes, err := nativeRenames(peers, raw)
	if err != nil || len(changes) != 1 || !validName(changes[0].Name) ||
		strings.EqualFold(changes[0].Name, peers[0].Name) || changes[0].Name == peers[1].Name {
		t.Fatalf("did not resolve duplicate name: %v", err)
	}
	p := changes[0]
	p.Name = peers[1].Name
	if p != peers[1] {
		t.Fatal("rename altered non-name fields")
	}
	peers[0].Name = strings.Repeat("я", 64)
	rows[0].Data["clientName"] = peers[0].Name
	rows[1].Data["clientName"] = peers[0].Name
	raw, _ = json.Marshal(rows)
	changes, err = nativeRenames(peers, raw)
	if err != nil || len(changes) != 1 || !validName(changes[0].Name) || !utf8.ValidString(changes[0].Name) || changes[0].Name == peers[0].Name {
		t.Fatal("failed to fit unique suffix into the Unicode name limit")
	}
}

// Simulate older uploads without the optional original-name field.
func nativeUpload(peers []peer) []byte {
	rows := make([]object, len(peers))
	for i, p := range peers {
		rows[i] = object{"clientId": p.Public, "userData": object{"clientName": p.Name}}
	}
	raw, _ := json.Marshal(rows)
	return raw
}

func TestNativeRenamePreservesConcurrentWebEdit(t *testing.T) {
	_, peers := nativeFixture()
	var rows []map[string]any
	if err := json.Unmarshal(nativeTable(peers), &rows); err != nil {
		t.Fatal(err)
	}
	peers[0].Name = "Web edit"
	rows[1]["userData"].(map[string]any)["clientName"] = "Mobile edit"
	raw, _ := json.Marshal(rows)
	changes, err := nativeRenames(peers, raw)
	if err != nil || len(changes) != 1 || changes[0].ID != peers[1].ID || changes[0].Name != "Mobile edit" {
		t.Fatal("an unchanged app row overwrote a newer web name", err)
	}
}

func TestNativeRenamesBatch(t *testing.T) {
	_, peers := nativeFixture()
	peers = append(peers, peer{ID: "desktop", Name: "Desktop", Public: "desktop-key"})
	original := slices.Clone(peers)
	incoming := slices.Clone(peers)
	incoming[0].Name, incoming[1].Name = "  Laptop  ", "ТЕЛЕФОН"
	slices.Reverse(incoming)
	changes, err := nativeRenames(peers, nativeUpload(incoming))
	want := slices.Clone(original[:2])
	want[0].Name, want[1].Name = "Laptop", "ТЕЛЕФОН"
	if err != nil || !slices.Equal(changes, want) || !slices.Equal(peers, original) {
		t.Fatalf("expected exactly two renames in storage order: %v", err)
	}

	// Even a swap must be writable in any order under SQLite's UNIQUE constraint.
	incoming = slices.Clone(peers)
	incoming[0].Name, incoming[1].Name = peers[1].Name, peers[0].Name
	changes, err = nativeRenames(peers, nativeUpload(incoming))
	if err != nil || len(changes) != 2 || changes[0].Name != "Телефон (2)" || changes[1].Name != "Ноутбук (2)" {
		t.Fatalf("old names not reserved across the batch: %v", err)
	}

	incoming[0].Name, incoming[1].Name = "New client", "new CLIENT"
	changes, err = nativeRenames(peers, nativeUpload(incoming))
	if err != nil || len(changes) != 2 || changes[0].Name != "New client" || changes[1].Name != "new CLIENT (2)" {
		t.Fatalf("new names not reserved across the batch: %v", err)
	}
	copy(peers, changes)
	if changes, err = nativeRenames(peers, nativeUpload(incoming)); err != nil || len(changes) != 0 {
		t.Fatal("replaying a normalized batch caused more renames")
	}
}

func TestNativeRenamesManyDuplicateNames(t *testing.T) {
	peers := make([]peer, 1024)
	for i := range peers {
		id := fmt.Sprint(i)
		peers[i] = peer{ID: id, Public: "key-" + id, Name: "old-" + id}
	}
	incoming := slices.Clone(peers)
	for i := range incoming {
		incoming[i].Name = strings.Repeat("я", 64)
	}
	changes, err := nativeRenames(peers, nativeUpload(incoming))
	if err != nil || len(changes) != len(peers) {
		t.Fatalf("lost changes from a large table: %v", err)
	}
	for i, p := range changes {
		suffix := ""
		if i > 0 {
			suffix = fmt.Sprintf(" (%d)", i+1)
		}
		if p.ID != peers[i].ID || p.Name != strings.Repeat("я", 64-len(suffix))+suffix {
			t.Fatalf("unexpected duplicate-name resolution at index %d", i)
		}
	}
}

func TestNativeRenamesRejectAmbiguousInput(t *testing.T) {
	_, peers := nativeFixture()
	row := func(i int, data string) string {
		return fmt.Sprintf(`{"clientId":%q,"userData":{%s}}`, peers[i].Public, data)
	}
	one := row(0, `"clientName":"Ноутбук"`)
	two := row(1, `"clientName":"Телефон"`)
	for name, body := range map[string]string{
		"missing":         one,
		"extra":           one + "," + two + "," + one,
		"duplicate id":    one + "," + one,
		"unrecognized id": one + "," + strings.Replace(two, peers[1].Public, "other", 1),
		"partial batch":   row(0, `"clientName":"a"`) + "," + row(1, `"clientName":"b\t"`),
		"missing name":    one + "," + row(1, `"creationDate":"now"`),
		"duplicate field": one + "," + row(1, `"clientName":"a","clientName":"b"`),
		"policy change":   one + "," + row(1, `"clientName":"a","enabled":true`),
		"bad name":        one + "," + row(1, `"clientName":"bad\nname"`),
		"bad syntax":      one + "," + two + "] [",
	} {
		t.Run(name, func(t *testing.T) {
			if changes, err := nativeRenames(peers, []byte("["+body+"]")); err == nil || len(changes) != 0 {
				t.Fatal("accepted an invalid table")
			}
		})
	}
	if _, err := nativeRenames(nil, []byte("null")); err == nil {
		t.Fatal("accepted null in place of []")
	}
}
