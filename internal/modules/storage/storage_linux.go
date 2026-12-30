//go:build linux

// Package storage reports RAID / ZFS / Btrfs health, read-only: /proc/mdstat
// is parsed directly, zpool and btrfs are queried only when installed.
package storage

import (
	"context"
	"encoding/json"
	"fmt"
	"html"
	"net/http"
	"os"
	"os/exec"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/slznw/homelab-monitor/pkg/api"
)

func init() { api.Register(func() api.Module { return &Module{} }) }

const (
	cacheTTL   = 10 * time.Second
	toolTimout = 5 * time.Second
)

// MDArray is one software RAID array from /proc/mdstat.
type MDArray struct {
	Name     string `json:"name"`
	Level    string `json:"level"`
	State    string `json:"state"`  // active | inactive
	Status   string `json:"status"` // ok | degraded | resyncing | inactive
	Active   int    `json:"active"`
	Total    int    `json:"total"`
	Detail   string `json:"detail,omitempty"` // resync/recovery progress line
	degraded bool
}

// ZFSPool is one row of `zpool list -H -o name,health,capacity`.
type ZFSPool struct {
	Name     string `json:"name"`
	Health   string `json:"health"`
	Capacity string `json:"capacity"`
}

// BtrfsFS is one filesystem from `btrfs filesystem show`.
type BtrfsFS struct {
	Label   string `json:"label,omitempty"`
	UUID    string `json:"uuid,omitempty"`
	Devices int    `json:"devices,omitempty"`
}

// Report is the full read-only snapshot served on /api/mod/storage/status.
type Report struct {
	At      time.Time `json:"at"`
	MD      []MDArray `json:"md"`
	ZFS     []ZFSPool `json:"zfs"`
	ZFSWarn string    `json:"zfs_warn,omitempty"` // non-empty when `zpool status -x` complains
	Btrfs   []BtrfsFS `json:"btrfs"`
	Errors  []string  `json:"errors,omitempty"`
}

// Module implements api.Module.
type Module struct {
	mu      sync.Mutex
	host    api.Host
	state   api.Status
	report  Report
	updated time.Time

	hasZpool bool
	hasBtrfs bool
}

func (m *Module) Name() string { return "storage" }
func (m *Module) Description() string {
	return "RAID / ZFS / Btrfs health (read-only): mdstat, zpool, btrfs"
}

func (m *Module) Init(h api.Host) error {
	m.mu.Lock()
	m.host = h
	_, zerr := exec.LookPath("zpool")
	_, berr := exec.LookPath("btrfs")
	m.hasZpool = zerr == nil
	m.hasBtrfs = berr == nil
	m.mu.Unlock()
	return nil
}

func (m *Module) Start(ctx context.Context) error {
	m.mu.Lock()
	m.state = api.Status{State: "running", Since: time.Now()}
	m.updated = time.Time{}
	m.mu.Unlock()

	if m.host != nil {
		m.host.Log().Info("collector started", "zpool", m.hasZpool, "btrfs", m.hasBtrfs)
	}
	go func() {
		m.refresh(ctx)
		t := time.NewTicker(cacheTTL)
		defer t.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-t.C:
				m.refresh(ctx)
			}
		}
	}()
	return nil
}

func (m *Module) Stop(context.Context) error {
	m.mu.Lock()
	m.state = api.Status{State: "stopped", Since: time.Now()}
	m.mu.Unlock()
	return nil
}

func (m *Module) Status() api.Status {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.state
}

func (m *Module) Widget() (api.Widget, bool) {
	m.mu.Lock()
	rep := m.report
	m.mu.Unlock()
	if rep.At.IsZero() {
		return api.Widget{}, false
	}

	rows := make([]api.Row, 0, 6)
	for _, a := range rep.MD {
		val := a.Status
		if a.Level != "" {
			val = a.Level + " " + val
		}
		if a.Total > 0 {
			val += fmt.Sprintf(" %d/%d", a.Active, a.Total)
		}
		rows = append(rows, api.Row{Label: "MD " + a.Name, Value: val, Hint: mdHint(a.Status)})
	}
	if len(rep.MD) == 0 {
		rows = append(rows, api.Row{Label: "MD", Value: "none"})
	}
	for _, p := range rep.ZFS {
		hint := "ok"
		if p.Health != "ONLINE" {
			hint = "crit"
		}
		rows = append(rows, api.Row{Label: "ZFS " + p.Name, Value: p.Health + " " + p.Capacity, Hint: hint})
	}
	if rep.ZFSWarn != "" {
		rows = append(rows, api.Row{Label: "ZFS alert", Value: "check panel", Hint: "warn"})
	}
	if len(rep.Btrfs) > 0 {
		rows = append(rows, api.Row{Label: "Btrfs", Value: fmt.Sprintf("%d fs", len(rep.Btrfs)), Hint: "ok"})
	}
	if len(rep.Errors) > 0 {
		rows = append(rows, api.Row{Label: "Errors", Value: fmt.Sprintf("%d", len(rep.Errors)), Hint: "warn"})
	}
	return api.Widget{Title: "Storage", Rows: rows}, true
}

// Metrics publishes array/pool health counters for alerts and /metrics.
func (m *Module) Metrics() map[string]float64 {
	m.mu.Lock()
	rep := m.report
	m.mu.Unlock()
	if rep.At.IsZero() {
		return nil
	}
	out := map[string]float64{
		"md_arrays":     float64(len(rep.MD)),
		"md_degraded":   0,
		"zfs_pools":     float64(len(rep.ZFS)),
		"zfs_unhealthy": 0,
		"btrfs_fs":      float64(len(rep.Btrfs)),
	}
	for _, a := range rep.MD {
		if a.Status != "ok" {
			out["md_degraded"]++
		}
	}
	for _, p := range rep.ZFS {
		if p.Health != "ONLINE" {
			out["zfs_unhealthy"]++
		}
	}
	return out
}

func (m *Module) Routes() map[string]http.HandlerFunc {
	return map[string]http.HandlerFunc{
		"status": m.handleStatus,
		"panel":  m.handlePanel,
	}
}

func (m *Module) handleStatus(w http.ResponseWriter, r *http.Request) {
	writeJSON(w, http.StatusOK, m.reportCached(r.Context()))
}

func (m *Module) handlePanel(w http.ResponseWriter, r *http.Request) {
	rep := m.reportCached(r.Context())

	m.mu.Lock()
	hasZpool, hasBtrfs := m.hasZpool, m.hasBtrfs
	m.mu.Unlock()

	var b strings.Builder
	b.WriteString(`<div class="mpanel">`)

	if len(rep.MD) > 0 {
		b.WriteString(`<table><thead><tr><th>md</th><th>level</th><th>state</th><th>members</th><th>status</th></tr></thead><tbody>`)
		for _, a := range rep.MD {
			members := "-"
			if a.Total > 0 {
				members = fmt.Sprintf("%d/%d", a.Active, a.Total)
			}
			fmt.Fprintf(&b, `<tr><td>%s</td><td>%s</td><td>%s</td><td>%s</td><td><span class="badge %s">%s</span> %s</td></tr>`,
				html.EscapeString(a.Name), html.EscapeString(a.Level), html.EscapeString(a.State), members,
				badge(a.Status), html.EscapeString(a.Status), html.EscapeString(a.Detail))
		}
		b.WriteString(`</tbody></table>`)
	}
	if len(rep.ZFS) > 0 {
		b.WriteString(`<table style="margin-top:8px"><thead><tr><th>zfs pool</th><th>health</th><th>capacity</th></tr></thead><tbody>`)
		for _, p := range rep.ZFS {
			hint := "ok"
			if p.Health != "ONLINE" {
				hint = "crit"
			}
			fmt.Fprintf(&b, `<tr><td>%s</td><td><span class="badge %s">%s</span></td><td>%s</td></tr>`,
				html.EscapeString(p.Name), hint, html.EscapeString(p.Health), html.EscapeString(p.Capacity))
		}
		b.WriteString(`</tbody></table>`)
	}
	if rep.ZFSWarn != "" {
		fmt.Fprintf(&b, `<p class="crit small">zpool status -x: %s</p>`,
			strings.ReplaceAll(html.EscapeString(rep.ZFSWarn), "\n", "<br>"))
	}
	if len(rep.Btrfs) > 0 {
		b.WriteString(`<table style="margin-top:8px"><thead><tr><th>btrfs label</th><th>uuid</th><th>devices</th></tr></thead><tbody>`)
		for _, f := range rep.Btrfs {
			label := f.Label
			if label == "" {
				label = "(none)"
			}
			fmt.Fprintf(&b, `<tr><td>%s</td><td>%s</td><td>%d</td></tr>`,
				html.EscapeString(label), html.EscapeString(f.UUID), f.Devices)
		}
		b.WriteString(`</tbody></table>`)
	}
	for _, e := range rep.Errors {
		fmt.Fprintf(&b, `<p class="crit small">%s</p>`, html.EscapeString(e))
	}
	if !hasZpool {
		b.WriteString(`<p class="muted small">zpool not installed — ZFS skipped</p>`)
	}
	if !hasBtrfs {
		b.WriteString(`<p class="muted small">btrfs not installed — Btrfs skipped</p>`)
	}
	if len(rep.MD) == 0 && len(rep.ZFS) == 0 && len(rep.Btrfs) == 0 {
		b.WriteString(`<p class="muted">no MD arrays, ZFS pools or Btrfs filesystems found</p>`)
	}
	b.WriteString(`<p class="muted">raw: <code>/api/mod/storage/status</code></p></div>`)

	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	_, _ = w.Write([]byte(b.String()))
}

func (m *Module) refresh(ctx context.Context) {
	rep := m.collect(ctx)
	m.mu.Lock()
	m.report = rep
	m.updated = time.Now()
	m.mu.Unlock()
}

func (m *Module) reportCached(ctx context.Context) Report {
	m.mu.Lock()
	if !m.updated.IsZero() && time.Since(m.updated) < cacheTTL {
		rep := m.report
		m.mu.Unlock()
		return rep
	}
	m.mu.Unlock()
	m.refresh(ctx)
	m.mu.Lock()
	rep := m.report
	m.mu.Unlock()
	return rep
}

func (m *Module) collect(ctx context.Context) Report {
	m.mu.Lock()
	hasZpool, hasBtrfs := m.hasZpool, m.hasBtrfs
	m.mu.Unlock()

	rep := Report{At: time.Now(), MD: readMD()}
	if hasZpool {
		pools, warn, err := readZFS(ctx)
		rep.ZFS, rep.ZFSWarn = pools, warn
		if err != nil {
			rep.Errors = append(rep.Errors, "zpool: "+err.Error())
		}
	}
	if hasBtrfs {
		fs, err := readBtrfs(ctx)
		rep.Btrfs = fs
		if err != nil {
			rep.Errors = append(rep.Errors, "btrfs: "+err.Error())
		}
	}
	return rep
}

// --- readers ----------------------------------------------------------------

var (
	mdPairRe  = regexp.MustCompile(`\[(\d+)/(\d+)\]`)
	mdFlagsRe = regexp.MustCompile(`\[[U_]+\]`)
)

// readMD parses /proc/mdstat. Pure file read, never fails the module.
func readMD() []MDArray {
	b, err := os.ReadFile("/proc/mdstat")
	if err != nil {
		return nil
	}
	return parseMD(string(b))
}

func parseMD(text string) []MDArray {
	var out []MDArray
	var cur *MDArray
	flush := func() {
		if cur == nil {
			return
		}
		a := *cur
		switch {
		case a.State != "active":
			a.Status = "inactive"
		case a.degraded || (a.Total > 0 && a.Active < a.Total):
			a.Status = "degraded"
		case a.Detail != "":
			a.Status = "resyncing"
		default:
			a.Status = "ok"
		}
		out = append(out, a)
		cur = nil
	}

	for _, line := range strings.Split(text, "\n") {
		if strings.TrimSpace(line) == "" {
			flush()
			continue
		}
		if line[0] != ' ' && line[0] != '\t' {
			flush()
			colon := strings.Index(line, " : ")
			if colon < 0 {
				continue
			}
			name := strings.TrimSpace(line[:colon])
			if !strings.HasPrefix(name, "md") {
				continue
			}
			f := strings.Fields(line[colon+3:])
			if len(f) == 0 {
				continue
			}
			a := &MDArray{Name: name, State: f[0]}
			if len(f) > 1 && !strings.Contains(f[1], "[") {
				a.Level = f[1]
			}
			cur = a
			continue
		}
		if cur == nil {
			continue
		}
		trimmed := strings.TrimSpace(line)
		if strings.Contains(trimmed, "resync") || strings.Contains(trimmed, "recovery") || strings.Contains(trimmed, "reshape") {
			cur.Detail = trimmed
			continue
		}
		if mm := mdPairRe.FindStringSubmatch(trimmed); mm != nil {
			// mdstat [n/m] is total/active, not active/total
			cur.Total, _ = strconv.Atoi(mm[1])
			cur.Active, _ = strconv.Atoi(mm[2])
		}
		if fl := mdFlagsRe.FindString(trimmed); fl != "" && strings.Contains(fl, "_") {
			cur.degraded = true
		}
	}
	flush()
	return out
}

func readZFS(ctx context.Context) ([]ZFSPool, string, error) {
	lctx, cancel := context.WithTimeout(ctx, toolTimout)
	defer cancel()
	out, err := exec.CommandContext(lctx, "zpool", "list", "-H", "-o", "name,health,capacity").Output()
	text := strings.TrimSpace(string(out))
	if strings.Contains(text, "no pools available") {
		return nil, "", nil
	}
	if err != nil {
		if text != "" {
			return nil, "", fmt.Errorf("%v: %s", err, text)
		}
		return nil, "", err
	}

	pools := parseZPoolList(text)
	if len(pools) == 0 {
		return nil, "", nil
	}

	// -x prints "all pools are healthy" or the first problem block
	sctx, scancel := context.WithTimeout(ctx, toolTimout)
	defer scancel()
	sout, serr := exec.CommandContext(sctx, "zpool", "status", "-x").Output()
	var warn string
	if serr == nil {
		st := strings.TrimSpace(string(sout))
		if st != "" && !strings.Contains(st, "all pools are healthy") {
			warn = st
		}
	}
	return pools, warn, nil
}

func parseZPoolList(text string) []ZFSPool {
	var pools []ZFSPool
	for _, line := range strings.Split(text, "\n") {
		f := strings.Fields(line)
		if len(f) < 3 {
			continue
		}
		pools = append(pools, ZFSPool{Name: f[0], Health: f[1], Capacity: f[2]})
	}
	return pools
}

func readBtrfs(ctx context.Context) ([]BtrfsFS, error) {
	bctx, cancel := context.WithTimeout(ctx, toolTimout)
	defer cancel()
	out, err := exec.CommandContext(bctx, "btrfs", "filesystem", "show").Output()
	text := string(out)
	if strings.Contains(text, "no btrfs filesystems") {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return parseBtrfsShow(text), nil
}

func parseBtrfsShow(text string) []BtrfsFS {
	var fs []BtrfsFS
	for _, line := range strings.Split(text, "\n") {
		trimmed := strings.TrimSpace(line)
		switch {
		case strings.HasPrefix(trimmed, "Label:"):
			rest := strings.TrimSpace(strings.TrimPrefix(trimmed, "Label:"))
			var f BtrfsFS
			if i := strings.Index(rest, "uuid:"); i >= 0 {
				f.Label = strings.TrimSpace(rest[:i])
				f.UUID = strings.TrimSpace(rest[i+len("uuid:"):])
			} else {
				f.Label = rest
			}
			f.Label = strings.Trim(strings.TrimSpace(f.Label), "'")
			if f.Label == "none" {
				f.Label = ""
			}
			fs = append(fs, f)
		case strings.HasPrefix(trimmed, "Total devices") && len(fs) > 0:
			fields := strings.Fields(trimmed)
			if len(fields) >= 3 {
				if n, perr := strconv.Atoi(fields[2]); perr == nil {
					fs[len(fs)-1].Devices = n
				}
			}
		}
	}
	return fs
}

func badge(status string) string {
	switch status {
	case "ok":
		return "ok"
	case "degraded", "inactive":
		return "crit"
	case "resyncing":
		return "warn"
	default:
		return "muted"
	}
}

func mdHint(status string) string {
	switch status {
	case "ok":
		return "ok"
	case "resyncing":
		return "warn"
	default:
		return "crit"
	}
}

func writeJSON(w http.ResponseWriter, code int, v any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(code)
	_ = json.NewEncoder(w).Encode(v)
}
