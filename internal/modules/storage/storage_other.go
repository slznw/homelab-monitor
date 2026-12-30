//go:build !linux

package storage

import (
	"context"
	"net/http"

	"github.com/slznw/homelab-monitor/pkg/api"
)

func init() { api.Register(func() api.Module { return &Module{} }) }

// Module is a stub so the core still builds and runs off Linux.
type Module struct{ state api.Status }

func (m *Module) Name() string { return "storage" }
func (m *Module) Description() string {
	return "RAID / ZFS / Btrfs health (linux only)"
}
func (m *Module) Init(api.Host) error { return nil }

func (m *Module) Start(context.Context) error {
	m.state = api.Status{State: "error", Message: "storage is linux-only"}
	return nil
}

func (m *Module) Stop(context.Context) error          { return nil }
func (m *Module) Status() api.Status                  { return m.state }
func (m *Module) Routes() map[string]http.HandlerFunc { return nil }
func (m *Module) Widget() (api.Widget, bool)          { return api.Widget{}, false }
