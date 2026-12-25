package hyperliquid

import (
	"sync"

	"github.com/KimSeogyu/parangsae/internal/execution"
)

const maxTrackedCloids = 16384

type cloidMap struct {
	mu      sync.RWMutex
	entries map[string]string
	ring    []string
	head    int
}

func newCloidMap() *cloidMap {
	return &cloidMap{
		entries: make(map[string]string, 256),
		ring:    make([]string, 0, 256),
	}
}

func (m *cloidMap) Remember(origClientOrderID string) {
	if m == nil || origClientOrderID == "" {
		return
	}
	wire, err := execution.NormalizeCloid128(origClientOrderID)
	if err != nil {
		return
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	if cur, ok := m.entries[wire]; ok {
		if cur == origClientOrderID {
			return
		}
		m.entries[wire] = origClientOrderID
		return
	}
	if len(m.ring) >= maxTrackedCloids {
		evict := m.ring[m.head]
		delete(m.entries, evict)
		m.ring[m.head] = wire
		m.head = (m.head + 1) % maxTrackedCloids
	} else {
		m.ring = append(m.ring, wire)
	}
	m.entries[wire] = origClientOrderID
}

func (m *cloidMap) Resolve(wireCloid string) string {
	if wireCloid == "" {
		return ""
	}
	norm, err := execution.NormalizeCloid128(wireCloid)
	if err != nil {
		return wireCloid
	}
	if m == nil {
		return norm
	}
	m.mu.RLock()
	orig, ok := m.entries[norm]
	m.mu.RUnlock()
	if ok && orig != "" {
		return orig
	}
	return norm
}
