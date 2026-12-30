package web

import (
	"fmt"
	"net/http"
	"runtime"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/slznw/homelab-monitor/internal/hub"
)

// handleMetrics serves Prometheus text exposition format 0.0.4: core metrics
// plus every metric published by running modules through api.Metrics.
func (s *Server) handleMetrics(w http.ResponseWriter, r *http.Request) {
	var b strings.Builder
	renderMetrics(&b, s.Version, s.started, time.Now(), s.Hub.Infos(), s.Hub.Metrics())
	w.Header().Set("Content-Type", "text/plain; version=0.0.4; charset=utf-8")
	_, _ = w.Write([]byte(b.String()))
}

func renderMetrics(b *strings.Builder, version string, started, now time.Time, infos []hub.Info, mod map[string]float64) {
	writeGauge(b, "homelab_up", "Whether the homelab-monitor process is up.", 1)

	b.WriteString("# HELP homelab_build_info Build information.\n")
	b.WriteString("# TYPE homelab_build_info gauge\n")
	fmt.Fprintf(b, "homelab_build_info{version=\"%s\",go=\"%s\"} 1\n",
		escLabel(version), escLabel(runtime.Version()))

	writeGauge(b, "homelab_uptime_seconds", "Process uptime in seconds.", now.Sub(started).Seconds())

	sort.Slice(infos, func(i, j int) bool { return infos[i].Name < infos[j].Name })
	b.WriteString("# HELP homelab_module_up Whether a module is running (1) or not (0).\n")
	b.WriteString("# TYPE homelab_module_up gauge\n")
	for _, in := range infos {
		up := 0
		if in.State == "running" {
			up = 1
		}
		fmt.Fprintf(b, "homelab_module_up{module=\"%s\"} %d\n", escLabel(in.Name), up)
	}

	// Module metrics: "<module>.<key>" -> homelab_<module>_<key>.
	// Built into a map first: sanitising different keys can collide, and
	// duplicate sample lines are invalid exposition format.
	names := make(map[string]float64, len(mod))
	for k, v := range mod {
		dot := strings.IndexByte(k, '.')
		if dot <= 0 || dot == len(k)-1 {
			continue
		}
		name := "homelab_" + promIdent(k[:dot]) + "_" + promIdent(k[dot+1:])
		names[name] = v
	}
	sorted := make([]string, 0, len(names))
	for n := range names {
		sorted = append(sorted, n)
	}
	sort.Strings(sorted)
	for _, n := range sorted {
		fmt.Fprintf(b, "%s %s\n", n, strconv.FormatFloat(names[n], 'g', -1, 64))
	}
}

func writeGauge(b *strings.Builder, name, help string, v float64) {
	b.WriteString("# HELP " + name + " " + help + "\n")
	b.WriteString("# TYPE " + name + " gauge\n")
	fmt.Fprintf(b, "%s %s\n", name, strconv.FormatFloat(v, 'g', -1, 64))
}

// promIdent turns an arbitrary metric component into [a-zA-Z0-9_].
func promIdent(s string) string {
	var b strings.Builder
	for _, r := range s {
		switch {
		case r >= 'a' && r <= 'z', r >= 'A' && r <= 'Z', r >= '0' && r <= '9', r == '_':
			b.WriteRune(r)
		default:
			b.WriteByte('_')
		}
	}
	if b.Len() == 0 {
		return "_"
	}
	return b.String()
}

// escLabel escapes a Prometheus label value: backslash, double quote, newline.
func escLabel(s string) string {
	r := strings.NewReplacer(`\`, `\\`, `"`, `\"`, "\n", `\n`)
	return r.Replace(s)
}
