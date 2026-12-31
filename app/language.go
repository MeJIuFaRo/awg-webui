package main

import (
	"bytes"
	"net/http"
	"os"
	"strings"
)

func (s *webServer) changeLanguage(w http.ResponseWriter, r *http.Request) {
	var input struct {
		Language *string `json:"language"`
	}
	if !decode(w, r, &input) {
		return
	}
	if input.Language == nil || (*input.Language != "" && *input.Language != "EN" && *input.Language != "RU") {
		failure(w, 400, "Выберите язык панели")
		return
	}
	id := currentAccount(r).ID
	// The shared browser cookie may have changed since this tab was opened.
	// A stale tab can reject a write, but can never choose a different account.
	if expected := r.Header.Get("X-AWG-Account"); expected != "" && expected != id {
		failure(w, 409, "Войдите заново")
		return
	}
	lang := *input.Language
	if s.editAccounts(w, r, func(b *accountBook) bool {
		if lang == "" {
			delete(b.Languages, id)
		} else {
			if b.Languages == nil {
				b.Languages = make(map[string]string)
			}
			b.Languages[id] = lang
		}
		return true
	}) {
		respond(w, 200, object{"language": lang})
	}
}

// Only expose supported language codes and the validated build ID to the browser.
func panelIndex(path, configured, uiBuild string) http.HandlerFunc {
	lang := "en"
	if strings.EqualFold(strings.TrimSpace(configured), "ru") {
		lang = "ru"
	}
	return func(w http.ResponseWriter, r *http.Request) {
		page, err := os.ReadFile(path)
		if err != nil {
			http.NotFound(w, r)
			return
		}
		if lang == "ru" {
			page = bytes.Replace(page, []byte(`<html lang="en">`), []byte(`<html lang="ru">`), 1)
		}
		if uiBuild != "" {
			page = bytes.Replace(page, []byte("<head>"), []byte(`<head><meta name="awg-ui-build" content="`+uiBuild+`">`), 1)
		}
		w.Header().Set("Content-Language", lang)
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		w.Write(page)
	}
}
