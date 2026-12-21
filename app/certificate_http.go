package main

import (
	"bytes"
	"encoding/json"
	"io"
	"net/http"
	"time"
)

const certificateRoute = "/api/v1/settings/certificate"

func (s *webServer) registerCertificate(mux *http.ServeMux) {
	for _, method := range []string{"GET", "PUT", "DELETE"} {
		mux.HandleFunc(method+" "+certificateRoute, s.certificateSettings)
	}
}

// The panel authenticates the user. The local Caddy supervisor owns the files.
// Never send user headers, filesystem paths or arbitrary upstream replies across this boundary.
func (s *webServer) certificateSettings(w http.ResponseWriter, r *http.Request) {
	var raw []byte
	if r.Method == http.MethodPut {
		var err error
		raw, err = io.ReadAll(http.MaxBytesReader(w, r.Body, 256<<10))
		if err != nil {
			failure(w, http.StatusRequestEntityTooLarge, "too_large")
			return
		}
		defer clear(raw)
	}
	if r.Method != http.MethodGet {
		lock, err := lockAccounts(s.authDir)
		if err != nil {
			failure(w, 503, "unavailable")
			return
		}
		defer lock.Close()
		if !s.liveAdministrator(w, r) {
			return
		}
	}
	req, err := http.NewRequestWithContext(r.Context(), r.Method, "http://local/certificate", bytes.NewReader(raw))
	if err != nil {
		failure(w, 503, "unavailable")
		return
	}
	req.Header.Set("Content-Type", "application/json")
	resp, err := s.certClient.Do(req)
	if err != nil {
		failure(w, 503, "unavailable")
		return
	}
	defer resp.Body.Close()
	var result struct {
		Mode        string `json:"mode,omitempty"`
		Host        string `json:"host,omitempty"`
		Fingerprint string `json:"fingerprint,omitempty"`
		Expires     int64  `json:"expires,omitempty"`
		Pending     bool   `json:"pending"`
		Error       string `json:"error,omitempty"`
	}
	if json.NewDecoder(io.LimitReader(resp.Body, 4096)).Decode(&result) != nil {
		failure(w, 503, "unavailable")
		return
	}
	if resp.StatusCode >= 400 {
		failure(w, resp.StatusCode, result.Error)
		return
	}
	s.certMu.Lock()
	s.certCheck = time.Time{}
	s.certMu.Unlock()
	respond(w, resp.StatusCode, result)
}
