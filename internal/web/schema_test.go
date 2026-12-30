package web

import (
	"strings"
	"testing"

	"github.com/slznw/homelab-monitor/pkg/api"
)

func TestValidateSettings(t *testing.T) {
	fields := []api.Field{
		{Key: "url", Type: "string"},
		{Key: "secret_tok", Type: "secret"},
		{Key: "on", Type: "bool", Default: "false"},
		{Key: "n", Type: "int"},
		{Key: "d", Type: "duration"},
		{Key: "list", Type: "list"},
		{Key: "mode", Type: "string", Options: []string{"a", "b"}},
		{Key: "numopt", Type: "string", Options: []string{"1", "2"}},
		{Key: "future", Type: "weird"},
	}

	good := map[string]string{
		"url":         "https://example.com/hook?x=1",
		"secret_tok":  "any value with spaces",
		"on":          "true",
		"n":           "-5",
		"d":           "1h30m",
		"list":        "a,b c",
		"mode":        "b",
		"numopt":      "1",
		"unknown_key": "kept as is",
	}
	if err := validateSettings(fields, good); err != nil {
		t.Fatalf("good settings rejected: %v", err)
	}

	// empty value = unset, always allowed (module falls back to default)
	empty := map[string]string{"on": "", "n": "", "d": "", "mode": "", "numopt": ""}
	if err := validateSettings(fields, empty); err != nil {
		t.Fatalf("empty values rejected: %v", err)
	}

	// unknown fields and unknown types never block a save
	if err := validateSettings(fields, map[string]string{"future": "whatever", "nope": "x"}); err != nil {
		t.Fatalf("unknown keys/types rejected: %v", err)
	}

	bad := []struct {
		settings map[string]string
		wantSub  string
	}{
		{map[string]string{"on": "yes"}, "true or false"},
		{map[string]string{"on": "2"}, "true or false"},
		{map[string]string{"n": "1.5"}, "integer"},
		{map[string]string{"n": "abc"}, "integer"},
		{map[string]string{"d": "10x"}, "duration"},
		{map[string]string{"mode": "c"}, "one of"},
		{map[string]string{"numopt": "3"}, "one of"},
	}
	for _, c := range bad {
		err := validateSettings(fields, c.settings)
		if err == nil {
			t.Errorf("expected error for %v", c.settings)
			continue
		}
		if !strings.Contains(err.Error(), c.wantSub) {
			t.Errorf("error %q does not mention %q", err.Error(), c.wantSub)
		}
	}
}

func TestValidateSettingsErrorNamesField(t *testing.T) {
	fields := []api.Field{{Key: "repeat_after", Type: "duration", Default: "30m"}}
	err := validateSettings(fields, map[string]string{"repeat_after": "soon"})
	if err == nil {
		t.Fatal("expected error")
	}
	want := "settings.repeat_after: must be a duration"
	if !strings.Contains(err.Error(), want) {
		t.Fatalf("error %q does not contain %q", err.Error(), want)
	}
}
