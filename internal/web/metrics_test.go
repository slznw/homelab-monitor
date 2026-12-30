package web

import (
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/slznw/homelab-monitor/internal/hub"
)

func TestRenderMetrics(t *testing.T) {
	started := time.Unix(1000, 0)
	now := started.Add(42 * time.Second)
	infos := []hub.Info{
		{Name: "system", State: "running"},
		{Name: "alerts", State: "error"},
		{Name: "storage", State: "stopped"},
		{Name: "systemd", State: "running"},
	}
	mod := map[string]float64{
		"system.disk_used_pct": 83.5,
		"system.cpu_percent":   1.25,
		"weird.mod-key:x":      7,
		"malformed":            9, // no dot -> skipped
	}

	var b strings.Builder
	renderMetrics(&b, "1.2.3", started, now, infos, mod)
	out := b.String()

	for _, want := range []string{
		"# TYPE homelab_up gauge\nhomelab_up 1\n",
		`homelab_build_info{version="1.2.3",go="`,
		"homelab_uptime_seconds 42\n",
		`homelab_module_up{module="alerts"} 0`,
		`homelab_module_up{module="system"} 1`,
		`homelab_module_up{module="systemd"} 1`,
		`homelab_module_up{module="storage"} 0`,
		"homelab_system_disk_used_pct 83.5\n",
		"homelab_system_cpu_percent 1.25\n",
		"homelab_weird_mod_key_x 7\n",
	} {
		if !strings.Contains(out, want) {
			t.Errorf("missing %q in:\n%s", want, out)
		}
	}
	if strings.Contains(out, "malformed") {
		t.Errorf("malformed key leaked into output:\n%s", out)
	}

	// module_up must be ordered by module name
	if strings.Index(out, `module="alerts"`) > strings.Index(out, `module="system"`) {
		t.Error("module_up lines are not sorted")
	}

	// every sample line: unique series (name+labels), float value
	seen := map[string]bool{}
	for _, line := range strings.Split(out, "\n") {
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		sp := strings.LastIndexByte(line, ' ')
		if sp < 0 {
			t.Errorf("sample line without value: %q", line)
			continue
		}
		series := line[:sp]
		if seen[series] {
			t.Errorf("duplicate series %q", series)
		}
		seen[series] = true
		if _, err := strconv.ParseFloat(line[sp+1:], 64); err != nil {
			t.Errorf("bad sample value in %q: %v", line, err)
		}
	}
}

func TestRenderMetricsCollisionKeepsSingleLine(t *testing.T) {
	var b strings.Builder
	// "a_b.c" and "a.b_c" sanitise to the same homelab_a_b_c
	renderMetrics(&b, "dev", time.Unix(0, 0), time.Unix(1, 0), nil, map[string]float64{
		"a_b.c": 1,
		"a.b_c": 2,
	})
	n := 0
	for _, line := range strings.Split(b.String(), "\n") {
		if strings.HasPrefix(line, "homelab_a_b_c ") {
			n++
		}
	}
	if n != 1 {
		t.Fatalf("collision produced %d lines, want 1:\n%s", n, b.String())
	}
}

func TestPromIdent(t *testing.T) {
	cases := map[string]string{
		"system":        "system",
		"disk_used_pct": "disk_used_pct",
		"mod-key:x/y":   "mod_key_x_y",
		"":              "_",
	}
	for in, want := range cases {
		if got := promIdent(in); got != want {
			t.Errorf("promIdent(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestEscLabel(t *testing.T) {
	got := escLabel("a\"b\\c\nd")
	want := `a\"b\\c\nd`
	if got != want {
		t.Fatalf("escLabel = %q, want %q", got, want)
	}
}
