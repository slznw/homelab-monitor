// Package logbuf keeps a bounded in-memory log ring and fans entries out to
// SSE subscribers. Nothing is written to disk by design; the process only
// echoes to stderr so journald can pick it up.
package logbuf

import (
	"fmt"
	"os"
	"sync"
	"time"

	"github.com/slznw/homelab-monitor/pkg/api"
)

// Entry is one log line.
type Entry struct {
	Seq     uint64         `json:"seq"`
	Time    time.Time      `json:"time"`
	Level   api.Level      `json:"level"`
	Module  string         `json:"module,omitempty"`
	Message string         `json:"message"`
	Fields  map[string]any `json:"fields,omitempty"`
}

// Buffer is a fixed-size ring. Memory use is capacity * sizeof(Entry).
type Buffer struct {
	mu   sync.RWMutex
	ring []Entry
	head int // next write slot
	n    int // number of valid entries
	seq  uint64
	subs map[chan Entry]struct{}
	echo bool
}

// New allocates a ring of the given capacity (minimum 16).
func New(capacity int) *Buffer {
	if capacity < 16 {
		capacity = 16
	}
	return &Buffer{
		ring: make([]Entry, capacity),
		subs: make(map[chan Entry]struct{}),
		echo: true,
	}
}

// Add appends an entry, assigns its sequence number and broadcasts it.
func (b *Buffer) Add(e Entry) {
	b.mu.Lock()
	b.seq++
	e.Seq = b.seq
	if e.Time.IsZero() {
		e.Time = time.Now()
	}
	b.ring[b.head] = e
	b.head = (b.head + 1) % len(b.ring)
	if b.n < len(b.ring) {
		b.n++
	}
	subs := make([]chan Entry, 0, len(b.subs))
	for ch := range b.subs {
		subs = append(subs, ch)
	}
	echo := b.echo
	b.mu.Unlock()

	if echo {
		prefix := ""
		if e.Module != "" {
			prefix = e.Module + ": "
		}
		fmt.Fprintf(os.Stderr, "%s %-5s %s%s\n", e.Time.Format("15:04:05"), e.Level, prefix, e.Message)
	}
	for _, ch := range subs {
		select {
		case ch <- e:
		default: // slow subscriber: drop, never block the logger
		}
	}
}

// Recent returns up to n newest entries, oldest first.
func (b *Buffer) Recent(n int) []Entry {
	b.mu.RLock()
	defer b.mu.RUnlock()
	if n <= 0 || n > b.n {
		n = b.n
	}
	out := make([]Entry, 0, n)
	start := (b.head - n + len(b.ring)) % len(b.ring)
	for i := 0; i < n; i++ {
		out = append(out, b.ring[(start+i)%len(b.ring)])
	}
	return out
}

// Since returns entries with Seq > seq, oldest first, at most limit of them
// (limit <= 0 means no limit).
func (b *Buffer) Since(seq uint64, limit int) []Entry {
	b.mu.RLock()
	defer b.mu.RUnlock()
	out := make([]Entry, 0, b.n)
	for i := 0; i < b.n; i++ {
		idx := (b.head - b.n + i + len(b.ring)) % len(b.ring)
		e := b.ring[idx]
		if e.Seq <= seq {
			continue
		}
		out = append(out, e)
		if limit > 0 && len(out) >= limit {
			break
		}
	}
	return out
}

// Cap reports the ring capacity.
func (b *Buffer) Cap() int { return len(b.ring) }

// Subscribe returns a channel of live entries and an unsubscribe func. The
// channel is never closed by the buffer: drop it after unsubscribing.
func (b *Buffer) Subscribe() (<-chan Entry, func()) {
	ch := make(chan Entry, 128)
	b.mu.Lock()
	b.subs[ch] = struct{}{}
	b.mu.Unlock()
	return ch, func() {
		b.mu.Lock()
		delete(b.subs, ch)
		b.mu.Unlock()
	}
}
