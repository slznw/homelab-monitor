//go:build linux

package system

import (
	"net/http"
	"net/http/httptest"
	"testing"
	"time"
)

func TestRingPointsWrap(t *testing.T) {
	ring := make([]HistoryPoint, 3)
	head, n := 0, 0
	push := func(v float64) {
		ring[head] = HistoryPoint{CPU: v}
		head = (head + 1) % len(ring)
		if n < len(ring) {
			n++
		}
	}

	push(1)
	push(2)
	got := ringPoints(ring, head, n)
	if len(got) != 2 || got[0].CPU != 1 || got[1].CPU != 2 {
		t.Fatalf("first two: %+v", got)
	}

	push(3)
	push(4)
	got = ringPoints(ring, head, n)
	if len(got) != 3 || got[0].CPU != 2 || got[1].CPU != 3 || got[2].CPU != 4 {
		t.Fatalf("after wrap: %+v", got)
	}
}

func TestHistoryBuckets(t *testing.T) {
	m := &Module{}
	base := time.Unix(1000, 0)
	samples := histBucket*histLongLen + histBucket/2
	for i := 0; i < samples; i++ {
		m.pushHistory(Snapshot{
			At:         base.Add(time.Duration(i) * sampleEvery),
			CPUPercent: float64(i % 100),
		})
	}

	if m.histN != histShortLen {
		t.Fatalf("short ring: n=%d want %d", m.histN, histShortLen)
	}
	if m.longN != histLongLen {
		t.Fatalf("long ring: n=%d want %d", m.longN, histLongLen)
	}

	pts := ringPoints(m.long, m.longHead, m.longN)
	if len(pts) != histLongLen {
		t.Fatalf("long points: %d", len(pts))
	}
	// bucket 0 = samples 0..11 -> avg(0..11) = 5.5
	if pts[0].CPU != 5.5 {
		t.Fatalf("first bucket cpu=%v want 5.5", pts[0].CPU)
	}
	wantAt := base.Add(0)
	if !pts[0].At.Equal(wantAt) {
		t.Fatalf("first bucket at=%v want %v", pts[0].At, wantAt)
	}
	// last bucket = samples 1788..1799 -> avg(88..99) = 93.5
	if last := pts[len(pts)-1]; last.CPU != 93.5 {
		t.Fatalf("last bucket cpu=%v want 93.5", last.CPU)
	}
}

func TestHandleHistoryWindows(t *testing.T) {
	m := &Module{}
	m.hist = make([]HistoryPoint, histShortLen)
	m.long = make([]HistoryPoint, histLongLen)
	m.pushHistory(Snapshot{At: time.Unix(1, 0), CPUPercent: 10})
	m.pushHistory(Snapshot{At: time.Unix(3, 0), CPUPercent: 20})

	for _, win := range []string{"", "5m", "1h"} {
		rec := httptest.NewRecorder()
		req := httptest.NewRequest(http.MethodGet, "/api/mod/system/history?window="+win, nil)
		m.handleHistory(rec, req)
		if rec.Code != http.StatusOK {
			t.Fatalf("window %q: status %d body %s", win, rec.Code, rec.Body.String())
		}
	}

	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodGet, "/api/mod/system/history?window=7d", nil)
	m.handleHistory(rec, req)
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("bad window: status %d", rec.Code)
	}
}
