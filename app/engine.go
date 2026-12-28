package main

import (
	"context"
	"errors"
	"path/filepath"

	"github.com/aimpact-client/aimpact-kit/models"
	"github.com/aimpact-client/aimpact-kit/pi"
)

// engine is what the AI settings drive: the app's own Pi, and prompts through it.
type engine struct {
	pi piInstaller
	// home is where the app keeps Pi's settings, a folder per provider.
	home     string
	models   func(models.Connection, context.Context) ([]models.Model, error)
	complete func(models.Connection, context.Context, models.Prompt) (string, error)
}

type piInstaller interface {
	Current() (version, executable string, err error)
	Latest(ctx context.Context) (string, error)
	Install(ctx context.Context, version string, progress func(done, total int64)) error
}

// openEngine returns what opens the app's Pi in dataDir.
func openEngine(dataDir string) func() (*engine, error) {
	return func() (*engine, error) {
		if dataDir == "" {
			return nil, errors.New("no data folder on this system")
		}
		installer, err := pi.New(filepath.Join(dataDir, "pi"), models.CheckPi)
		if err != nil {
			return nil, err
		}
		return &engine{pi: installer, home: filepath.Join(dataDir, "pi-home"),
			models: models.Connection.Models, complete: models.Connection.Complete}, nil
	}
}

// providerHome keeps a service being tried from changing the one in use.
func (e *engine) providerHome(provider string) string { return filepath.Join(e.home, provider) }
