//go:build !linux || !cgo

package hub

import (
	"errors"

	"github.com/slznw/homelab-monitor/pkg/api"
)

const pluginsSupported = false

func loadPluginFile(string) (api.Module, error) {
	return nil, errors.New("plugins need linux + cgo")
}
