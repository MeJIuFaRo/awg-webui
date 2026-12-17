package main

import (
	"encoding/json"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"testing"
	"time"
)

func TestAdministratorChangesLiveLevels(t *testing.T) {
	server := newWebServer(seedLegacyHTTPAccount(t, accountHTTPLegacyPassword))
	j := testJournal(t, t.TempDir(), "UTC")
	j.levelFile = filepath.Join(t.TempDir(), "levels.json")
	server.eventsClient = &http.Client{Transport: journalTransport{handler: j.handler()}}
	client := accountHTTPClient{handler: server.handler()}
	admin, _ := client.login(t, "admin", accountHTTPLegacyPassword, administrator)
	const password = "test moderation credential"
	admin.create(t, "reader", password, moderator)
	reader, _ := client.login(t, "reader", password, moderator)
	options := loggingSettings{Levels: []string{"DEBUG"}, Rotation: "size", SizeMB: 10, Hours: 24}
	const path = "/api/v1/settings/logging"
	reader.call(t, "PUT", path, options, 403)
	admin.call(t, "PUT", path, options, 200)
	data, err := os.ReadFile(j.levelFile)
	if err != nil || string(data) != `{"levels":["DEBUG"]}` {
		t.Fatalf("unexpected shared levels: %s (%v)", data, err)
	}
	options.Levels = []string{"WARNING", "ERROR"}
	admin.call(t, "PUT", path, options, 200)
	data, err = os.ReadFile(j.levelFile)
	if err != nil || string(data) != `{"levels":["WARNING","ERROR"]}` {
		t.Fatalf("could not disable DEBUG: %s (%v)", data, err)
	}
}

func TestPublishLevels(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(t.TempDir(), "levels.json")
	j := testJournal(t, dir, "UTC")
	j.levelFile = path
	if err := j.publishLevels(); err != nil {
		t.Fatal(err)
	}
	check := func(want ...string) {
		t.Helper()
		data, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		var payload map[string][]string
		if err := json.Unmarshal(data, &payload); err != nil || len(payload) != 1 || !slices.Equal(payload["levels"], want) {
			t.Fatalf("unexpected public policy %s", data)
		}
	}
	check("ERROR", "WARNING")
	write := func() {
		t.Helper()
		now := time.Now()
		entry, ok := parseEvent(eventPacket(30, "awg-ui-edge", "DEBUG test measurement"), now)
		if !ok || j.write(entry, now) != nil {
			t.Fatal("could not ingest test entry")
		}
	}
	write()
	if len(j.files) != 0 {
		t.Fatal("unexpected DEBUG on disk")
	}
	journalAPI(t, j, "PUT", "settings/logging", `{"levels":["INFO","DEBUG"],"rotation":"size","sizeMB":10,"hours":24}`, 200)
	check("INFO", "DEBUG")
	write()
	journalAPI(t, j, "PUT", "settings/logging", `{"levels":["ERROR"],"rotation":"size","sizeMB":10,"hours":24}`, 200)
	check("ERROR")
	write()
	rows := journalAPI(t, j, "GET", "events", "", 200)["events"].([]any)
	if len(rows) != 1 || rows[0].(map[string]any)["level"] != "DEBUG" {
		t.Fatalf("unexpected events: %v", rows)
	}
	j.levelFile = filepath.Join(dir, "missing", "levels.json")
	journalAPI(t, j, "PUT", "settings/logging", `{"levels":["DEBUG"],"rotation":"size","sizeMB":10,"hours":24}`, 500)
	check("ERROR")
	if !slices.Equal(j.config.Logging.Levels, []string{"ERROR"}) {
		t.Fatal("failed write changed in-memory levels")
	}
	after := testJournal(t, dir, "UTC")
	after.levelFile = path
	if err := after.publishLevels(); err != nil {
		t.Fatal(err)
	}
	check("ERROR")
}
