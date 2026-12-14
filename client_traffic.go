package main

import (
	"crypto/sha256"
	"slices"
	"sync"
)

// Bound the rings to 24 MiB of point data in the web process. Large client
// lists share a shorter window, always at the original six-second cadence.
const clientPointBudget = 1 << 20

func clientPointLimit(peers int) int {
	return min(int(trafficWindow/trafficInterval), clientPointBudget/max(1, peers))
}

type clientTraffic struct {
	mu    sync.RWMutex
	byID  map[string]*clientSeries
	limit int
}

type clientSeries struct {
	buf         []trafficPoint
	first, size int
}

func (s *clientSeries) at(i int) trafficPoint {
	return s.buf[(s.first+i)%len(s.buf)]
}

func (s *clientSeries) resize(n int) {
	buf := make([]trafficPoint, n)
	for i := range s.size {
		buf[i] = s.at(i)
	}
	s.buf, s.first = buf, 0
}

func (s *clientSeries) trim(now int64, limit int) {
	for s.size > 0 && s.at(s.size-1).Time > now {
		s.size--
	}
	for s.size > 0 && (s.size > limit || s.at(0).Time <= now-trafficWindow.Milliseconds()) {
		s.first = (s.first + 1) % len(s.buf)
		s.size--
	}
	if s.size > 0 && len(s.buf) > limit {
		s.resize(limit)
	}
}

func (s *clientSeries) add(p trafficPoint, limit int) {
	if s.size == limit {
		s.first = (s.first + 1) % len(s.buf)
		s.size--
	} else if s.size == len(s.buf) {
		s.resize(min(limit, max(16, 2*s.size)))
	}
	s.buf[(s.first+s.size)%len(s.buf)] = p
	s.size++
}

func (h *clientTraffic) record(now int64, previous trafficSample, next trafficSnapshot) clientRates {
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.byID == nil {
		h.byID = make(map[string]*clientSeries)
	}
	peers := len(next.clients) + len(next.disabled)
	if peers > clientPointBudget {
		// Larger than the maximum supported /16, even at one slot per peer.
		clear(h.byID)
		return nil
	}
	if next.clients != nil || h.limit == 0 {
		h.limit = clientPointLimit(peers)
	}
	limit := h.limit
	for id, s := range h.byID {
		// Only a complete roster can distinguish deletion from an outage.
		_, enabled := next.clients[id]
		s.trim(now, limit)
		if s.size == 0 || (next.clients != nil && !enabled && !next.disabled[id]) {
			delete(h.byID, id)
		}
	}
	if next.clients == nil {
		return nil
	}
	rates := make(clientRates, peers)
	for id := range next.disabled {
		rates[sha256.Sum256([]byte(id))] = trafficPoint{}
	}
	scale := previous.scale(next.trafficSample)
	for id, after := range next.clients {
		key := sha256.Sum256([]byte(id))
		before, ok := previous.clients[id]
		if scale == 0 || !ok || after.rx < before.rx || after.tx < before.tx {
			rates[key] = trafficPoint{}
			continue
		}
		if h.byID[id] == nil {
			h.byID[id] = new(clientSeries)
		}
		p := trafficPoint{
			Time: next.at.UnixMilli(),
			RX:   float64(after.rx-before.rx) * 8 / scale,
			TX:   float64(after.tx-before.tx) * 8 / scale,
		}
		h.byID[id].add(p, limit)
		rates[key] = p
	}
	return rates
}

func (h *clientTraffic) points(id string, now, since int64) []trafficPoint {
	points, _, _ := h.recent(id, now, since)
	return points
}

// Return the live tail and the last timestamp that may need a disk lookup.
func (h *clientTraffic) recent(id string, now, since int64) ([]trafficPoint, int64, int) {
	h.mu.RLock()
	defer h.mu.RUnlock()
	limit := h.limit
	if limit == 0 {
		limit = clientPointLimit(0)
	}
	s := h.byID[id]
	points := []trafficPoint{}
	if s == nil || s.size == 0 {
		return points, now, limit
	}
	start := max(now-trafficWindow.Milliseconds(), since)
	for i := s.size - 1; i >= 0; i-- {
		p := s.at(i)
		if p.Time <= start {
			break
		}
		if p.Time <= now {
			points = append(points, p)
		}
	}
	slices.Reverse(points)
	return points, min(now, s.at(0).Time-1), limit
}
