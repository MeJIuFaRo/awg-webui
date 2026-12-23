package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net"
	"net/http"
	"os"
	"strings"
	"sync"
	"time"
	"unicode"
	"unicode/utf8"
)

const relayFile = "relays.json"
const relayLimit = 32

// Only this non-secret metadata is persisted. Each operation requires fresh
// credentials. The installation ID also identifies our rule on a shared relay.
type relayEntry struct {
	ID          string `json:"id"`
	Name        string `json:"name"`
	SSHHost     string `json:"sshHost"`
	SSHPort     int    `json:"sshPort"`
	Username    string `json:"username"`
	Fingerprint string `json:"fingerprint"`
	Endpoint    string `json:"endpoint"`
	Port        int    `json:"port"`
	TargetHost  string `json:"targetHost,omitempty"`
	TargetIP    string `json:"targetIP"`
	TargetPort  int    `json:"targetPort"`
	State       string `json:"state"`
}

func (e relayEntry) valid() bool {
	return relayID.MatchString(e.ID) && strings.TrimSpace(e.Name) != "" &&
		utf8.RuneCountInString(e.Name) <= 64 && strings.IndexFunc(e.Name, unicode.IsControl) < 0 &&
		relayHost(e.SSHHost) && validRelayPort(e.SSHPort) && relayLogin.MatchString(e.Username) &&
		validRelayFingerprint(e.Fingerprint) && relayHost(e.Endpoint) &&
		(validRelayPort(e.Port) || (e.Port == 0 && e.State == "pending")) &&
		(e.TargetHost == "" || (relayHost(e.TargetHost) && !relayIPv4(e.TargetHost))) &&
		relayIPv4(e.TargetIP) && validStoredVPNPort(e.TargetPort) && (e.State == "pending" || e.State == "active")
}

func (e relayEntry) sharesAddress(other relayEntry) bool {
	return e.SSHHost == other.SSHHost || e.Endpoint == other.Endpoint || e.Fingerprint == other.Fingerprint
}

type relayTarget struct {
	Host   string `json:"host"`
	Port   int    `json:"port"`
	Legacy bool   `json:"legacy"`
}

func installedTarget(ctx context.Context) (relayTarget, error) {
	var t relayTarget
	ctx, cancel := context.WithTimeout(ctx, 4*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, "http://agent/relay-target", nil)
	if err != nil {
		return t, err
	}
	client := unixClient(sockAgent)
	defer client.CloseIdleConnections()
	resp, err := client.Do(req)
	if err != nil {
		return t, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != 200 || json.NewDecoder(io.LimitReader(resp.Body, 4096)).Decode(&t) != nil || !validStoredVPNPort(t.Port) {
		return t, errors.New("relay_unavailable")
	}
	return t, nil
}

type relayManager struct {
	dir     string
	mu      sync.Mutex
	target  func(context.Context) (relayTarget, error)
	lookup  relayLookup
	probe   func(context.Context, string, int) (string, string)
	execute func(context.Context, string, relayEntry, relayCredentials, []int) (relayReply, string)
}

func newRelayManager(dir string) *relayManager {
	return &relayManager{dir: dir, target: installedTarget, lookup: net.DefaultResolver.LookupNetIP, probe: probeRelay, execute: manageRelay}
}

func (m *relayManager) load() ([]relayEntry, error) {
	list := []relayEntry{}
	data, err := readAuthFile(m.dir, relayFile)
	if errors.Is(err, os.ErrNotExist) {
		return list, nil
	}
	if err != nil || json.Unmarshal(data, &list) != nil || list == nil || len(list) > relayLimit {
		return nil, errors.New("relay_storage")
	}
	seen := map[string]bool{}
	for _, entry := range list {
		if !entry.valid() || seen[entry.ID] {
			return nil, errors.New("relay_storage")
		}
		seen[entry.ID] = true
	}
	return list, nil
}

func (m *relayManager) save(list []relayEntry) error {
	data, err := json.Marshal(list)
	if err != nil {
		return err
	}
	return writeAuthFile(m.dir, relayFile, data, false)
}

// The web layer accepts only saved IDs. Never proxy arbitrary browser-supplied
// endpoints or SSH fields to the agent.
type profileRoute struct {
	Direct     bool   `json:"direct,omitempty"`
	Endpoint   string `json:"endpoint,omitempty"`
	Port       int    `json:"port,omitempty"`
	TargetPort int    `json:"targetPort,omitempty"`
}

func (m *relayManager) profileRequest(data []byte) ([]byte, string) {
	var request struct {
		RelayID string `json:"relayId"`
	}
	if len(data) != 0 {
		decoder := json.NewDecoder(bytes.NewReader(data))
		decoder.DisallowUnknownFields()
		if decoder.Decode(&request) != nil || decoder.Decode(&struct{}{}) != io.EOF {
			return nil, "relay_invalid"
		}
	}
	if request.RelayID == "" {
		return []byte("{}"), ""
	}
	route := profileRoute{Direct: request.RelayID == "direct"}
	if !route.Direct {
		list, err := m.load()
		if err != nil {
			return nil, "relay_storage"
		}
		for _, e := range list {
			if e.ID == request.RelayID && e.State == "active" {
				route = profileRoute{Endpoint: e.Endpoint, Port: e.Port, TargetPort: e.TargetPort}
				break
			}
		}
		if route.Endpoint == "" {
			return nil, "relay_not_found"
		}
	}
	body, _ := json.Marshal(route)
	return body, ""
}

// Operate on a copy: an exported profile must never change existing clients,
// the server's listen port, or the default cascade from .env.
func profileConfig(c config, body io.Reader) (config, string) {
	var route profileRoute
	decoder := json.NewDecoder(body)
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&route); err == io.EOF {
		return c, ""
	} else if err != nil || decoder.Decode(&struct{}{}) != io.EOF {
		return c, "relay_invalid"
	}
	if route.Direct {
		c.Cascade, c.CascadePort = "", 0
	} else if route != (profileRoute{}) {
		if !relayHost(route.Endpoint) || !validRelayPort(route.Port) {
			return c, "relay_invalid"
		}
		if route.TargetPort != c.Port {
			return c, "relay_target_changed"
		}
		c.Cascade, c.CascadePort = route.Endpoint, route.Port
	}
	return c, ""
}
