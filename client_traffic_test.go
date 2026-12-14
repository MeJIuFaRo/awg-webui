package main

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"
)

func TestClientTraffic(t *testing.T) {
	var history clientTraffic
	var previous trafficSample
	start := time.Unix(1_700_000_000, 0)
	sample := func(seconds, uptime int64, clients map[string]trafficCounters, disabled ...string) {
		t.Helper()
		now := start.Add(time.Duration(seconds) * time.Second)
		next := trafficSnapshot{trafficSample{now, uptime, clients}, map[string]bool{}}
		for _, id := range disabled {
			next.disabled[id] = true
		}
		history.record(now.UnixMilli(), previous, next)
		previous = next.trafficSample
	}
	const large = 1 << 60
	sample(0, 100, map[string]trafficCounters{"a": {large, 0}, "b": {0, 5}})
	sample(6, 106, map[string]trafficCounters{"a": {large + 750_000, 1_500_000}, "b": {0, 0}})
	if len(history.points("b", previous.at.UnixMilli(), 0)) != 0 {
		t.Fatal("counter reset produced a point")
	}
	sample(12, 112, map[string]trafficCounters{"a": {large + 750_000, 1_500_000}, "c": {1, 1}})
	sample(18, 118, map[string]trafficCounters{"c": {1, 1}}, "a")
	sample(24, 124, map[string]trafficCounters{"a": {0, 0}})
	sample(30, 130, map[string]trafficCounters{"a": {3_000_000, 0}})
	sample(36, 1, map[string]trafficCounters{"a": {3_000_000, 0}})
	sample(60, 25, map[string]trafficCounters{"a": {3_000_000, 0}})
	history.record(start.UnixMilli()+66_000, previous, trafficSnapshot{})
	now := start.UnixMilli() + 66_000
	want := []trafficPoint{{start.UnixMilli() + 6000, 1, 2}, {start.UnixMilli() + 12000, 0, 0}, {start.UnixMilli() + 30000, 4, 0}}
	if got := history.points("a", now, 0); !slices.Equal(got, want) {
		t.Fatalf("independent measurements, disable or gaps: %+v", got)
	}
	if got := history.points("c", now, 0); len(got) != 0 {
		t.Fatalf("deleted client retained traffic: %+v", got)
	}
	history.record(want[2].Time+trafficWindow.Milliseconds(), trafficSample{}, trafficSnapshot{})
	if len(history.byID) != 0 {
		t.Fatal("expired histories survived agent outage")
	}
}

func TestClientTrafficRing(t *testing.T) {
	var s clientSeries
	h := clientTraffic{byID: map[string]*clientSeries{"a": &s}}
	for i := int64(1); i <= 25; i++ {
		s.add(trafficPoint{Time: i}, 20)
	}
	if got := h.points("a", 25, 0); len(got) != 20 || got[0].Time != 6 || got[19].Time != 25 {
		t.Fatalf("ring wrapped out of order: %+v", got)
	}
	s.trim(24, 3)
	s.add(trafficPoint{Time: 26}, 4)
	want := []trafficPoint{{Time: 23}, {Time: 24}, {Time: 26}}
	if got := h.points("a", 26, 22); !slices.Equal(got, want) {
		t.Fatalf("resize or clock rollback: %+v", got)
	}
}

func TestClientTrafficAPI(t *testing.T) {
	// No database is available. Client history must work independently.
	var h trafficHistory
	now := time.Now().Add(-time.Minute)
	client := &http.Client{Transport: trafficTransport(func(*http.Request) (*http.Response, error) {
		body := `{"healthy":true,"uptime":20,"clients":[{"id":"a","enabled":true,"rx":750000,"tx":0},{"id":"b","enabled":false}]}`
		return &http.Response{StatusCode: 200, Body: io.NopCloser(strings.NewReader(body))}, nil
	})}
	next := readTraffic(t.Context(), client)
	next.at = now
	before := trafficSample{now.Add(-trafficInterval), 14, map[string]trafficCounters{"a": {0, 0}}}
	h.clients.record(now.UnixMilli(), before, next)
	if !next.disabled["b"] {
		t.Fatal("disabled client missing from status")
	}
	for _, tc := range []struct {
		query string
		want  []trafficPoint
	}{
		{"client=a", []trafficPoint{{now.UnixMilli(), 1, 0}}},
		{"client=a&since=" + strconv.FormatInt(now.UnixMilli(), 10), []trafficPoint{}},
		{"client=unknown", []trafficPoint{}},
		{"client=", nil}, {"client=a&client=b", nil}, {"client=a&minutes=720", nil},
		{"client=a&minutes=1440&since=0", nil}, {"client=&minutes=43200", nil},
	} {
		w := httptest.NewRecorder()
		r := httptest.NewRequest("GET", "/api/v1/traffic?"+tc.query, nil)
		h.handle(w, r)
		if tc.want == nil {
			if w.Code != 400 {
				t.Errorf("invalid %q returned %d", tc.query, w.Code)
			}
			continue
		}
		var result struct {
			Client      string
			Now, StepMs int64
			Points      []trafficPoint
		}
		if w.Code != 200 || json.Unmarshal(w.Body.Bytes(), &result) != nil || result.Client != r.URL.Query().Get("client") ||
			result.StepMs != 6000 || result.Now < now.UnixMilli() || result.Points == nil || !slices.Equal(result.Points, tc.want) {
			t.Errorf("%s returned %d %s", tc.query, w.Code, w.Body.String())
		}
	}
}
