//go:build linux

// Package system is the host-metrics module: CPU, RAM, swap, disk, network,
// load and uptime, read straight from /proc and statfs. No dependencies, no
// subprocesses.
package system

import (
	"context"
	"encoding/json"
	"fmt"
	"html"
	"net/http"
	"os"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/slznw/homelab-monitor/pkg/api"
)

func init() { api.Register(func() api.Module { return &Module{} }) }

const (
	sampleEvery = 2 * time.Second

	histShortLen = 150 // 5m of raw 2s samples
	histLongLen  = 150 // 1h, one bucket per histBucket samples (24s)
	histBucket   = 12
)

// HistoryPoint is one compact metrics sample for the history graph. Everything
// is a percentage or a rate so the UI can share one 0..100 sparkline.
type HistoryPoint struct {
	At    time.Time `json:"at"`
	CPU   float64   `json:"cpu_percent"`
	Mem   float64   `json:"mem_used_pct"`
	Swap  float64   `json:"swap_used_pct"`
	Disk  float64   `json:"disk_used_pct"`
	Load1 float64   `json:"load1"`
	NetRx float64   `json:"net_rx_rate"`
	NetTx float64   `json:"net_tx_rate"`
}

// Snapshot is one point-in-time reading of the host.
type Snapshot struct {
	At         time.Time  `json:"at"`
	Hostname   string     `json:"hostname"`
	Kernel     string     `json:"kernel"`
	UptimeSec  float64    `json:"uptime_sec"`
	Load       [3]float64 `json:"load"`
	CPUCores   int        `json:"cpu_cores"`
	CPUPercent float64    `json:"cpu_percent"`
	MemTotal   uint64     `json:"mem_total"`
	MemUsed    uint64     `json:"mem_used"`
	SwapTotal  uint64     `json:"swap_total"`
	SwapUsed   uint64     `json:"swap_used"`
	DiskPath   string     `json:"disk_path"`
	DiskTotal  uint64     `json:"disk_total"`
	DiskUsed   uint64     `json:"disk_used"`
	NetRxTotal uint64     `json:"net_rx_total"`
	NetTxTotal uint64     `json:"net_tx_total"`
	NetRxRate  float64    `json:"net_rx_rate"`
	NetTxRate  float64    `json:"net_tx_rate"`
}

type cpuTimes struct{ idle, total uint64 }
type netTotals struct{ rx, tx uint64 }

// Module implements api.Module.
type Module struct {
	mu    sync.Mutex
	host  api.Host
	state api.Status
	snap  Snapshot

	cpu  cpuTimes
	net  netTotals
	have bool
	at   time.Time

	// history rings: hist is raw 2s samples (5m), long is averaged buckets (1h)
	hist     []HistoryPoint
	histHead int
	histN    int
	long     []HistoryPoint
	longHead int
	longN    int
	acc      HistoryPoint
	accN     int
}

func (m *Module) Name() string { return "system" }
func (m *Module) Description() string {
	return "Host metrics from /proc: cpu, ram, swap, disk, net, load, uptime"
}

func (m *Module) Init(h api.Host) error {
	m.mu.Lock()
	m.host = h
	m.mu.Unlock()
	return nil
}

func (m *Module) Start(ctx context.Context) error {
	m.mu.Lock()
	m.state = api.Status{State: "running", Since: time.Now()}
	m.snap = Snapshot{}
	m.have = false
	m.at = time.Time{}
	m.hist = make([]HistoryPoint, histShortLen)
	m.histHead, m.histN = 0, 0
	m.long = make([]HistoryPoint, histLongLen)
	m.longHead, m.longN = 0, 0
	m.acc = HistoryPoint{}
	m.accN = 0
	m.mu.Unlock()

	h := m.host
	if h != nil {
		h.Log().Info("sampler started", "interval", sampleEvery.String())
	}
	go m.loop(ctx)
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

func (m *Module) loop(ctx context.Context) {
	t := time.NewTicker(sampleEvery)
	defer t.Stop()
	m.sample()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
			m.sample()
		}
	}
}

func (m *Module) sample() {
	now := time.Now()
	s := Snapshot{At: now, DiskPath: "/", CPUCores: runtime.NumCPU()}
	s.Hostname, _ = os.Hostname()
	s.Kernel = readTrim("/proc/sys/kernel/osrelease")
	s.UptimeSec = readUptime()
	s.Load = readLoad()

	m.mu.Lock()
	defer m.mu.Unlock()

	if c, err := readCPU(); err == nil {
		if m.have {
			dt := float64(c.total - m.cpu.total)
			di := float64(c.idle - m.cpu.idle)
			if dt > 0 {
				s.CPUPercent = clamp((dt-di)/dt*100, 0, 100)
			}
		}
		m.cpu = c
		m.have = true
	}

	if mt, mu, st, su, err := readMem(); err == nil {
		s.MemTotal, s.MemUsed, s.SwapTotal, s.SwapUsed = mt, mu, st, su
	}

	if total, used, err := readDisk("/"); err == nil {
		s.DiskTotal, s.DiskUsed = total, used
	}

	if n, err := readNet(); err == nil {
		if !m.at.IsZero() {
			if dt := now.Sub(m.at).Seconds(); dt > 0 {
				if n.rx >= m.net.rx {
					s.NetRxRate = float64(n.rx-m.net.rx) / dt
				}
				if n.tx >= m.net.tx {
					s.NetTxRate = float64(n.tx-m.net.tx) / dt
				}
			}
		}
		m.net = n
		s.NetRxTotal, s.NetTxTotal = n.rx, n.tx
	}

	m.at = now
	m.snap = s
	m.pushHistory(s)
}

// pushHistory appends to the 5m ring and folds every histBucket samples into
// a 1h bucket. Caller holds m.mu.
func (m *Module) pushHistory(s Snapshot) {
	if len(m.hist) == 0 {
		m.hist = make([]HistoryPoint, histShortLen)
	}
	p := HistoryPoint{
		At:    s.At,
		CPU:   s.CPUPercent,
		Mem:   ratio(s.MemUsed, s.MemTotal),
		Swap:  ratio(s.SwapUsed, s.SwapTotal),
		Disk:  ratio(s.DiskUsed, s.DiskTotal),
		Load1: s.Load[0],
		NetRx: s.NetRxRate,
		NetTx: s.NetTxRate,
	}
	m.hist[m.histHead] = p
	m.histHead = (m.histHead + 1) % len(m.hist)
	if m.histN < len(m.hist) {
		m.histN++
	}

	if m.accN == 0 {
		m.acc = p
		m.accN = 1
	} else {
		m.acc.CPU += p.CPU
		m.acc.Mem += p.Mem
		m.acc.Swap += p.Swap
		m.acc.Disk += p.Disk
		m.acc.Load1 += p.Load1
		m.acc.NetRx += p.NetRx
		m.acc.NetTx += p.NetTx
		m.accN++
	}
	if m.accN < histBucket {
		return
	}
	avg := m.acc
	n := float64(m.accN)
	avg.CPU /= n
	avg.Mem /= n
	avg.Swap /= n
	avg.Disk /= n
	avg.Load1 /= n
	avg.NetRx /= n
	avg.NetTx /= n
	if len(m.long) == 0 {
		m.long = make([]HistoryPoint, histLongLen)
	}
	m.long[m.longHead] = avg
	m.longHead = (m.longHead + 1) % len(m.long)
	if m.longN < len(m.long) {
		m.longN++
	}
	m.accN = 0
}

func (m *Module) Widget() (api.Widget, bool) {
	m.mu.Lock()
	s := m.snap
	m.mu.Unlock()
	if s.At.IsZero() {
		return api.Widget{}, false
	}

	rows := []api.Row{
		{Label: "CPU", Value: fmt.Sprintf("%.1f%%", s.CPUPercent), Hint: hintPct(s.CPUPercent, 80, 95)},
		{Label: "RAM", Value: fmt.Sprintf("%s / %s", fmtBytes(s.MemUsed), fmtBytes(s.MemTotal)), Hint: hintPct(ratio(s.MemUsed, s.MemTotal), 80, 95)},
	}
	if s.SwapTotal > 0 {
		rows = append(rows, api.Row{Label: "Swap", Value: fmt.Sprintf("%s / %s", fmtBytes(s.SwapUsed), fmtBytes(s.SwapTotal))})
	}
	rows = append(rows,
		api.Row{Label: "Disk /", Value: fmt.Sprintf("%s / %s", fmtBytes(s.DiskUsed), fmtBytes(s.DiskTotal)), Hint: hintPct(ratio(s.DiskUsed, s.DiskTotal), 80, 92)},
		api.Row{Label: "Net", Value: fmt.Sprintf("rx %s/s  tx %s/s", fmtBytes(uint64(s.NetRxRate)), fmtBytes(uint64(s.NetTxRate)))},
		api.Row{Label: "Load", Value: fmt.Sprintf("%.2f %.2f %.2f", s.Load[0], s.Load[1], s.Load[2])},
		api.Row{Label: "Uptime", Value: fmtDur(s.UptimeSec)},
	)
	return api.Widget{Title: "System", Rows: rows}, true
}

// Metrics publishes the current snapshot for alerts and /metrics.
func (m *Module) Metrics() map[string]float64 {
	m.mu.Lock()
	s := m.snap
	m.mu.Unlock()
	if s.At.IsZero() {
		return nil
	}
	return map[string]float64{
		"cpu_percent":   s.CPUPercent,
		"mem_used":      float64(s.MemUsed),
		"mem_total":     float64(s.MemTotal),
		"mem_used_pct":  ratio(s.MemUsed, s.MemTotal),
		"swap_used_pct": ratio(s.SwapUsed, s.SwapTotal),
		"disk_used":     float64(s.DiskUsed),
		"disk_total":    float64(s.DiskTotal),
		"disk_used_pct": ratio(s.DiskUsed, s.DiskTotal),
		"load1":         s.Load[0],
		"net_rx_rate":   s.NetRxRate,
		"net_tx_rate":   s.NetTxRate,
		"uptime_sec":    s.UptimeSec,
		"cpu_cores":     float64(s.CPUCores),
	}
}

func (m *Module) Routes() map[string]http.HandlerFunc {
	return map[string]http.HandlerFunc{
		"snapshot": func(w http.ResponseWriter, r *http.Request) {
			m.mu.Lock()
			s := m.snap
			m.mu.Unlock()
			w.Header().Set("Content-Type", "application/json; charset=utf-8")
			_ = json.NewEncoder(w).Encode(s)
		},
		"history": m.handleHistory,
		"panel":   m.handlePanel,
	}
}

// handleHistory serves the metrics ring: ?window=5m (default, raw 2s samples)
// or ?window=1h (24s averages).
func (m *Module) handleHistory(w http.ResponseWriter, r *http.Request) {
	win := r.URL.Query().Get("window")
	if win == "" {
		win = "5m"
	}
	var (
		pts  []HistoryPoint
		step float64
	)
	m.mu.Lock()
	switch win {
	case "5m":
		pts = ringPoints(m.hist, m.histHead, m.histN)
		step = sampleEvery.Seconds()
	case "1h":
		pts = ringPoints(m.long, m.longHead, m.longN)
		step = sampleEvery.Seconds() * histBucket
	default:
		m.mu.Unlock()
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "window must be 5m or 1h"})
		return
	}
	m.mu.Unlock()

	writeJSON(w, http.StatusOK, map[string]any{
		"window":   win,
		"step_sec": step,
		"points":   pts,
	})
}

// ringPoints returns the n newest entries of a ring, oldest first.
func ringPoints(ring []HistoryPoint, head, n int) []HistoryPoint {
	out := make([]HistoryPoint, 0, n)
	if len(ring) == 0 || n <= 0 {
		return out
	}
	start := (head - n + len(ring)) % len(ring)
	for i := 0; i < n; i++ {
		out = append(out, ring[(start+i)%len(ring)])
	}
	return out
}

func writeJSON(w http.ResponseWriter, code int, v any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(code)
	_ = json.NewEncoder(w).Encode(v)
}

func (m *Module) handlePanel(w http.ResponseWriter, r *http.Request) {
	m.mu.Lock()
	s := m.snap
	m.mu.Unlock()

	var b strings.Builder
	b.WriteString(`<div class="kv">`)
	pairs := [][2]string{
		{"host", s.Hostname},
		{"kernel", s.Kernel},
		{"cores", strconv.Itoa(s.CPUCores)},
		{"cpu", fmt.Sprintf("%.1f%%", s.CPUPercent)},
		{"load", fmt.Sprintf("%.2f %.2f %.2f", s.Load[0], s.Load[1], s.Load[2])},
		{"uptime", fmtDur(s.UptimeSec)},
		{"memory", fmt.Sprintf("%s used of %s", fmtBytes(s.MemUsed), fmtBytes(s.MemTotal))},
		{"swap", fmt.Sprintf("%s used of %s", fmtBytes(s.SwapUsed), fmtBytes(s.SwapTotal))},
		{"disk /", fmt.Sprintf("%s used of %s", fmtBytes(s.DiskUsed), fmtBytes(s.DiskTotal))},
		{"net rx", fmt.Sprintf("%s total, %s/s", fmtBytes(s.NetRxTotal), fmtBytes(uint64(s.NetRxRate)))},
		{"net tx", fmt.Sprintf("%s total, %s/s", fmtBytes(s.NetTxTotal), fmtBytes(uint64(s.NetTxRate)))},
		{"sampled", s.At.Format(time.RFC3339)},
	}
	for _, p := range pairs {
		fmt.Fprintf(&b, `<div class="kvr"><span>%s</span><b>%s</b></div>`, html.EscapeString(p[0]), html.EscapeString(p[1]))
	}
	b.WriteString(`</div>`)
	b.WriteString(`<p class="muted">raw: <code>/api/mod/system/snapshot</code> · history: <code>/api/mod/system/history?window=5m|1h</code></p>`)

	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	_, _ = w.Write([]byte(b.String()))
}

// --- readers ----------------------------------------------------------------

func readCPU() (cpuTimes, error) {
	b, err := os.ReadFile("/proc/stat")
	if err != nil {
		return cpuTimes{}, err
	}
	for _, line := range strings.Split(string(b), "\n") {
		if !strings.HasPrefix(line, "cpu ") {
			continue
		}
		f := strings.Fields(line)[1:]
		var v [8]uint64
		for i := 0; i < len(f) && i < len(v); i++ {
			v[i], _ = strconv.ParseUint(f[i], 10, 64)
		}
		idle := v[3] + v[4] // idle + iowait
		var total uint64
		for _, x := range v {
			total += x
		}
		return cpuTimes{idle: idle, total: total}, nil
	}
	return cpuTimes{}, fmt.Errorf("no aggregate cpu line")
}

func readMem() (total, used, swapTotal, swapUsed uint64, err error) {
	b, err := os.ReadFile("/proc/meminfo")
	if err != nil {
		return
	}
	var mt, ma, st, sf uint64
	for _, line := range strings.Split(string(b), "\n") {
		f := strings.Fields(line)
		if len(f) < 2 {
			continue
		}
		v, perr := strconv.ParseUint(f[1], 10, 64)
		if perr != nil {
			continue
		}
		v *= 1024
		switch f[0] {
		case "MemTotal:":
			mt = v
		case "MemAvailable:":
			ma = v
		case "SwapTotal:":
			st = v
		case "SwapFree:":
			sf = v
		}
	}
	if mt == 0 {
		return 0, 0, 0, 0, fmt.Errorf("MemTotal missing")
	}
	if ma <= mt {
		used = mt - ma
	}
	swapTotal = st
	if sf <= st {
		swapUsed = st - sf
	}
	return mt, used, swapTotal, swapUsed, nil
}

func readDisk(path string) (total, used uint64, err error) {
	var st syscall.Statfs_t
	if err := syscall.Statfs(path, &st); err != nil {
		return 0, 0, err
	}
	total = st.Blocks * uint64(st.Bsize)
	free := st.Bavail * uint64(st.Bsize)
	if free <= total {
		used = total - free
	}
	return total, used, nil
}

func readNet() (netTotals, error) {
	b, err := os.ReadFile("/proc/net/dev")
	if err != nil {
		return netTotals{}, err
	}
	var n netTotals
	for _, line := range strings.Split(string(b), "\n") {
		colon := strings.IndexByte(line, ':')
		if colon < 0 {
			continue
		}
		iface := strings.TrimSpace(line[:colon])
		if iface == "lo" {
			continue
		}
		f := strings.Fields(line[colon+1:])
		if len(f) < 9 {
			continue
		}
		rx, _ := strconv.ParseUint(f[0], 10, 64)
		tx, _ := strconv.ParseUint(f[8], 10, 64)
		n.rx += rx
		n.tx += tx
	}
	return n, nil
}

func readUptime() float64 {
	b, err := os.ReadFile("/proc/uptime")
	if err != nil {
		return 0
	}
	f := strings.Fields(string(b))
	if len(f) == 0 {
		return 0
	}
	v, _ := strconv.ParseFloat(f[0], 64)
	return v
}

func readLoad() [3]float64 {
	var out [3]float64
	b, err := os.ReadFile("/proc/loadavg")
	if err != nil {
		return out
	}
	f := strings.Fields(string(b))
	for i := 0; i < 3 && i < len(f); i++ {
		out[i], _ = strconv.ParseFloat(f[i], 64)
	}
	return out
}

func readTrim(path string) string {
	b, err := os.ReadFile(path)
	if err != nil {
		return ""
	}
	return strings.TrimSpace(string(b))
}

// --- formatting -------------------------------------------------------------

func fmtBytes(v uint64) string {
	const unit = 1024
	if v < unit {
		return fmt.Sprintf("%d B", v)
	}
	div, exp := uint64(unit), 0
	for n := v / unit; n >= unit; n /= unit {
		div *= unit
		exp++
	}
	return fmt.Sprintf("%.1f %ciB", float64(v)/float64(div), "KMGTPE"[exp])
}

func fmtDur(sec float64) string {
	d := time.Duration(sec) * time.Second
	if d < time.Minute {
		return d.String()
	}
	days := int(d.Hours()) / 24
	hours := int(d.Hours()) % 24
	mins := int(d.Minutes()) % 60
	if days > 0 {
		return fmt.Sprintf("%dd %dh %dm", days, hours, mins)
	}
	return fmt.Sprintf("%dh %dm", hours, mins)
}

func clamp(v, lo, hi float64) float64 {
	if v < lo {
		return lo
	}
	if v > hi {
		return hi
	}
	return v
}

func ratio(a, b uint64) float64 {
	if b == 0 {
		return 0
	}
	return float64(a) / float64(b) * 100
}

func hintPct(pct, warn, crit float64) string {
	switch {
	case pct >= crit:
		return "crit"
	case pct >= warn:
		return "warn"
	default:
		return "ok"
	}
}
