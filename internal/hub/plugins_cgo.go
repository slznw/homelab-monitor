//go:build linux && cgo

package hub

import (
	"errors"
	"fmt"
	"plugin"

	"github.com/slznw/homelab-monitor/pkg/api"
)

const pluginsSupported = true

// loadPluginFile opens a .so and pulls the Module symbol out of it.
//
// plugin.Lookup on an exported variable returns a pointer to it, so both
// `var Module = func() api.Module {...}` and `func Module() api.Module` are
// accepted, plus a plain value.
//
// Go plugins are only compatible with a host built by the same Go toolchain,
// with cgo enabled, with the same module versions and the same build flags
// (notably: never -trimpath one side only). That is why the Makefile and the
// Dockerfile build the core and the plugins identically.
func loadPluginFile(path string) (api.Module, error) {
	p, err := plugin.Open(path)
	if err != nil {
		return nil, err
	}
	sym, err := p.Lookup("Module")
	if err != nil {
		return nil, errors.New("missing exported symbol Module")
	}

	var build func() api.Module
	switch s := sym.(type) {
	case func() api.Module:
		build = s
	case *func() api.Module:
		if s == nil {
			return nil, errors.New("Module is a nil pointer")
		}
		build = *s
	case api.Module:
		build = func() api.Module { return s }
	case *api.Module:
		if s == nil || *s == nil {
			return nil, errors.New("Module is a nil pointer")
		}
		build = func() api.Module { return *s }
	default:
		return nil, fmt.Errorf("Module has type %T, want func() api.Module", sym)
	}

	m := build()
	if m == nil {
		return nil, errors.New("Module() returned nil")
	}
	return m, nil
}
