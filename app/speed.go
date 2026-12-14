package main

import (
	"crypto/rand"
	"io"
	"net/http"
	"strconv"
)

// Bandwidth tests are same-origin, authenticated and bounded. No upload is
// stored and no traffic is sent to a third-party measurement service.
func registerSpeed(mux *http.ServeMux) {
	mux.HandleFunc("GET /api/v1/speed/ping", func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(http.StatusNoContent) })
	slots := make(chan struct{}, 2)
	limited := func(handler http.HandlerFunc) http.HandlerFunc {
		return func(w http.ResponseWriter, r *http.Request) {
			select {
			case slots <- struct{}{}:
				defer func() { <-slots }()
			default:
				failure(w, 429, "Проверка скорости уже выполняется")
				return
			}
			w.Header().Set("Cache-Control", "no-store, no-transform")
			handler(w, r)
		}
	}
	mux.HandleFunc("GET /api/v1/speed/download", limited(func(w http.ResponseWriter, r *http.Request) {
		n, e := strconv.ParseInt(r.URL.Query().Get("bytes"), 10, 32)
		if e != nil || n < 1 || n > 16<<20 {
			failure(w, 400, "Запрошен недопустимый размер")
			return
		}
		w.Header().Set("Content-Type", "application/octet-stream")
		w.Header().Set("Content-Encoding", "identity")
		w.Header().Set("Content-Length", strconv.FormatInt(n, 10))
		_, _ = io.CopyN(w, rand.Reader, n)
	}))
	mux.HandleFunc("POST /api/v1/speed/upload", limited(func(w http.ResponseWriter, r *http.Request) {
		const maxBytes = 8 << 20
		if r.Header.Get("Content-Type") != "application/octet-stream" {
			failure(w, 415, "Неверный формат измерения")
			return
		}
		if r.ContentLength > maxBytes {
			failure(w, 413, "Превышен размер порции")
			return
		}
		n, e := io.Copy(io.Discard, http.MaxBytesReader(w, r.Body, maxBytes))
		if e != nil {
			failure(w, 413, "Ошибка передачи данных")
			return
		}
		if n == 0 {
			failure(w, 400, "Нет данных для измерения")
			return
		}
		w.WriteHeader(http.StatusNoContent)
	}))
}
