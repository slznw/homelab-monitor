package web

import (
	"fmt"
	"net/http"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/slznw/homelab-monitor/internal/config"
	"github.com/slznw/homelab-monitor/pkg/api"
)

func (s *Server) handleModuleSchema(w http.ResponseWriter, r *http.Request) {
	name := r.PathValue("name")
	fields, ok := s.Hub.Schema(name)
	if !ok {
		writeJSON(w, http.StatusNotFound, errBody(fmt.Errorf("module %q has no settings schema", name)))
		return
	}
	if fields == nil {
		fields = []api.Field{}
	}
	writeJSON(w, http.StatusOK, fields)
}

// validateConfig checks every module that advertises a schema. Modules
// without a schema (and modules the hub does not know) are left alone.
func (s *Server) validateConfig(cfg config.Config) error {
	names := make([]string, 0, len(cfg.Modules))
	for name := range cfg.Modules {
		names = append(names, name)
	}
	sort.Strings(names)
	for _, name := range names {
		mc := cfg.Modules[name]
		if len(mc.Settings) == 0 {
			continue
		}
		fields, ok := s.Hub.Schema(name)
		if !ok {
			continue
		}
		if err := validateSettings(fields, mc.Settings); err != nil {
			return fmt.Errorf("modules.%s.%v", name, err)
		}
	}
	return nil
}

// validateSettings checks values of known fields against their types and
// options. Unknown keys are preserved: plugins and older configs may carry
// keys this core knows nothing about.
func validateSettings(fields []api.Field, settings map[string]string) error {
	byKey := make(map[string]api.Field, len(fields))
	for _, f := range fields {
		byKey[f.Key] = f
	}
	keys := make([]string, 0, len(settings))
	for k := range settings {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	for _, k := range keys {
		f, known := byKey[k]
		if !known {
			continue
		}
		if err := validateValue(f, settings[k]); err != nil {
			return fmt.Errorf("settings.%s: %v", k, err)
		}
	}
	return nil
}

func validateValue(f api.Field, raw string) error {
	if raw == "" {
		return nil // unset: the module falls back to its default
	}
	if len(f.Options) > 0 {
		for _, o := range f.Options {
			if o == raw {
				return nil
			}
		}
		return fmt.Errorf("must be one of: %s", strings.Join(f.Options, ", "))
	}
	switch f.Type {
	case "bool":
		if _, err := strconv.ParseBool(strings.TrimSpace(raw)); err != nil {
			return fmt.Errorf("must be true or false")
		}
	case "int":
		if _, err := strconv.Atoi(strings.TrimSpace(raw)); err != nil {
			return fmt.Errorf("must be an integer")
		}
	case "duration":
		if _, err := time.ParseDuration(strings.TrimSpace(raw)); err != nil {
			return fmt.Errorf("must be a duration like 30m or 10s")
		}
	case "string", "secret", "list", "":
		// any non-empty string is valid
	default:
		// a type from a newer module than this core: do not block saving
	}
	return nil
}
