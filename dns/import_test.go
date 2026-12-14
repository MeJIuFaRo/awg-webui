package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http/httptest"
	"reflect"
	"slices"
	"strings"
	"sync"
	"testing"
)

const importPath = apiRoot + "/rules/import"

func TestRuleImport(t *testing.T) {
	dir := t.TempDir()
	s := testService(t, dir)
	h := s.control()
	request(t, h, "PUT", apiRoot+"/rules", `{"rules":[{"id":"keep","domain":"first.test","upstreams":["9.9.9.9"]}]}`, 200)
	before := s.current()
	text := "\ufeff# header\r\n\r\nExample.com.\t1.1.1.1 8.8.8.8  # backup\r\n*.example.com tls://1.1.1.1\r\n"
	body, _ := json.Marshal(map[string]string{"text": text})
	request(t, h, "POST", importPath, string(body), 200)
	calls := 0
	s.fetch = func(_ context.Context, raw string, limit int64) (string, error) {
		calls++
		if raw != "https://example.com/routes.json" || limit != 1<<20 {
			t.Fatalf("unexpected download %q with limit %d", raw, limit)
		}
		return `[{"id":"keep","domain":"Other.test","upstreams":["9.9.9.9"],"enabled":false,"subdomains":true},
			{"domain":"last.test","upstreams":["tcp://1.1.1.1"]}]`, nil
	}
	got := request(t, h, "POST", importPath, `{"url":"https://example.com/routes.json"}`, 200)
	if got != request(t, h, "GET", apiRoot, "", 200) || strings.Contains(got, "routes.json") || calls != 1 {
		t.Fatalf("unexpected status after URL import: %s", got)
	}
	rules := s.current().cfg.Rules
	if len(rules) != 5 || !reflect.DeepEqual(before.cfg.Rules, rules[:1]) ||
		rules[1].Domain != "example.com" || !rules[1].Enabled || rules[1].Subdomains ||
		!slices.Equal(rules[1].Upstreams, []string{"udp://1.1.1.1:53", "udp://8.8.8.8:53"}) ||
		!rules[2].matches("a.example.com") || rules[2].matches("example.com") ||
		rules[3].Domain != "other.test" || rules[3].Enabled || !rules[3].Subdomains ||
		rules[3].ID == "" || rules[3].ID == "keep" || !rules[4].Enabled {
		t.Fatalf("incorrect imported rules: %+v", rules)
	}
	if restored := testService(t, dir).current().cfg.Rules; !reflect.DeepEqual(rules, restored) {
		t.Fatalf("restored rules differ: %+v", restored)
	}
}

func TestRuleImportRejectedAtomically(t *testing.T) {
	dir := t.TempDir()
	s := testService(t, dir)
	h := s.control()
	initial := request(t, h, "PUT", apiRoot+"/rules", `{"rules":[{"domain":"keep.test","upstreams":["9.9.9.9"]}]}`, 200)
	before := s.current()
	s.fetch = func(_ context.Context, raw string, _ int64) (string, error) {
		switch raw {
		case "https://example.com/unavailable":
			return "", errors.New("unavailable")
		case "https://example.com/large":
			return "test.example 1.1.1.1 #" + strings.Repeat("a", 1<<20), nil
		case "https://example.com/binary":
			return "test.example 1.1.1.1 #\xff", nil
		}
		t.Fatalf("invalid source reached fetch: %q", raw)
		return "", nil
	}
	for _, body := range []string{
		`{}`, `null`, `{"text":null}`, `{"text":""}`, `{"text":"# empty"}`,
		`{"text":"one.test 1.1.1.1","url":null}`, `{"url":"","text":"one.test 1.1.1.1"}`,
		`{"text":"a.test 1.1.1.1","text":"b.test 8.8.8.8"}`, `{"file":"local.txt"}`,
		`{"url":"file:///tmp/routes.txt"}`, `{"url":"https://localhost/routes"}`,
		`{"url":"http://127.0.0.1/"}`, `{"url":"https://[::1]/"}`, `{"url":"http://10.0.0.1/"}`,
		`{"url":"https://example.com/unavailable"}`, `{"url":"https://example.com/large"}`,
		`{"url":"https://example.com/binary"}`, `{"text":"[]"}`, `{"text":"[{}]"}`,
		`{"text":"[{\"domain\":\"a.test\",\"upstreams\":[\"1.1.1.1\"]}] []"}`,
		`{"text":"[{\"domain\":\"a.test\",\"upstreams\":[\"1.1.1.1\"],\"extra\":1}]"}`,
		`{"text":"ok.test 1.1.1.1\nmissing.test"}`, `{"text":"ok.test 1.1.1.1\nbad..test 8.8.8.8"}`,
		`{"text":"ok.test 1.1.1.1\nbad.test file:///bad"}`,
		`{"text":"a.test 1.1.1.1 1.1.1.1 1.1.1.1 1.1.1.1 1.1.1.1 1.1.1.1 1.1.1.1"}`,
		`{"text":"a.test 1.1.1.1\nA.Test. 8.8.8.8"}`, `{"text":"a.test 1.1.1.1\nKEEP.test. 1.1.1.1"}`,
		`{"text":"a.test 1.1.1.1 #` + strings.Repeat("x", 1<<20) + `"}`,
		`{"text":"a.test 1.1.1.1"}` + strings.Repeat(" ", 2<<20),
	} {
		request(t, h, "POST", importPath, body, 400)
		if s.current() != before || request(t, h, "GET", apiRoot, "", 200) != initial {
			t.Fatal("failed import changed active state")
		}
	}
	if got := request(t, testService(t, dir).control(), "GET", apiRoot, "", 200); got != initial {
		t.Fatalf("failed import changed stored rules: %s", got)
	}
}

func TestRuleImportLimits(t *testing.T) {
	s := testService(t, t.TempDir())
	h := s.control()
	huge := "[" + strings.Repeat("{},", 349000) + "{}]"
	if got := request(t, h, "POST", importPath, `{"text":"`+huge+`"}`, 400); !strings.Contains(got, "256") {
		t.Fatalf("array did not hit rule limit before per-rule validation: %s", got)
	}
	if got := request(t, h, "PUT", apiRoot+"/rules", `{"rules":`+huge+`}`, 400); !strings.Contains(got, "256") {
		t.Fatalf("full replacement did not hit rule limit: %s", got)
	}
	request(t, h, "PUT", apiRoot+"/rules", `{"rules":[]}`+strings.Repeat(" ", 1<<20), 200)
	var text strings.Builder
	for i := range 256 {
		fmt.Fprintf(&text, "d%d.test 1.1.1.1\n", i)
	}
	text.WriteString("#")
	text.WriteString(strings.Repeat("x", (1<<20)-text.Len()))
	body, _ := json.Marshal(map[string]string{"text": text.String()})
	request(t, h, "POST", importPath, string(body), 200)
	request(t, h, "POST", importPath, `{"text":"extra.test 8.8.8.8"}`, 400)
	if n := len(s.current().cfg.Rules); n != 256 {
		t.Fatalf("got %d rules, want 256", n)
	}
}

func TestRuleImportDuringEdit(t *testing.T) {
	for _, duplicate := range []bool{false, true} {
		t.Run(fmt.Sprintf("duplicate=%t", duplicate), func(t *testing.T) {
			s := testService(t, t.TempDir())
			h := s.control()
			started, release := make(chan struct{}), make(chan struct{})
			unblock := sync.OnceFunc(func() { close(release) })
			defer unblock()
			s.fetch = func(context.Context, string, int64) (string, error) {
				close(started)
				<-release
				return "new.test 1.1.1.1", nil
			}
			done := make(chan *httptest.ResponseRecorder, 1)
			go func() {
				w := httptest.NewRecorder()
				h.ServeHTTP(w, httptest.NewRequest("POST", importPath, strings.NewReader(`{"url":"https://example.com/routes"}`)))
				done <- w
			}()
			select {
			case <-started:
			case w := <-done:
				t.Fatalf("request ended without fetch: %s", w.Body)
			}
			domain, wantCode, wantLen := "edited.test", 200, 2
			if duplicate {
				domain, wantCode, wantLen = "new.test", 400, 1
			}
			request(t, h, "PUT", apiRoot+"/rules", fmt.Sprintf(`{"rules":[{"domain":%q,"upstreams":["8.8.8.8"]}]}`, domain), 200)
			unblock()
			w := <-done
			rules := s.current().cfg.Rules
			if w.Code != wantCode || len(rules) != wantLen || rules[0].Domain != domain || rules[0].Upstreams[0] != "udp://8.8.8.8:53" {
				t.Fatalf("lost concurrent edit: %d %s", w.Code, w.Body)
			}
		})
	}
}
