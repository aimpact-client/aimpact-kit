package main

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"runtime"

	"github.com/aimpact-client/aimpact-kit/models"
	"github.com/aimpact-client/aimpact-kit/pi"
)

// engine is what the AI settings drive: the CLIs, and the app's own Pi.
type engine struct {
	agents agents
	pi     piInstaller
	// home is where the app keeps Pi's settings, a folder per provider.
	home   string
	signIn func(ctx context.Context, c models.Connection) error
	close  func()
}

type agents interface {
	Discover(ctx context.Context) ([]models.Installed, error)
	CheckPi(ctx context.Context, executable string) error
	Status(ctx context.Context, c models.Connection) (models.Status, error)
	Models(ctx context.Context, c models.Connection) ([]models.Model, error)
	Complete(ctx context.Context, c models.Connection, p models.Prompt) (string, error)
}

type piInstaller interface {
	Current() (version, executable string, err error)
	Latest(ctx context.Context) (string, error)
	Install(ctx context.Context, version string, progress func(done, total int64)) error
}

// openEngine returns what starts the sidecar and opens the app's Pi in dataDir.
func openEngine(dataDir string) func() (*engine, error) {
	return func() (*engine, error) {
		if dataDir == "" {
			return nil, errors.New("no data folder on this system")
		}
		sidecar, err := sidecarPath()
		if err != nil {
			return nil, err
		}
		r, err := models.Start(sidecar)
		if err != nil {
			return nil, err
		}
		installer, err := pi.New(filepath.Join(dataDir, "pi"), r.CheckPi)
		if err != nil {
			r.Close()
			return nil, err
		}
		return &engine{agents: r, pi: installer, home: filepath.Join(dataDir, "pi-home"), signIn: models.SignIn,
			close: func() { r.Close() }}, nil
	}
}

// sidecarPath is KIT_MODELS_BIN while developing, else kit-models beside the
// app's executable.
func sidecarPath() (string, error) {
	path := os.Getenv("KIT_MODELS_BIN")
	if path == "" {
		self, err := os.Executable()
		if err != nil {
			return "", err
		}
		path = filepath.Join(filepath.Dir(self), "kit-models")
		if runtime.GOOS == "windows" {
			path += ".exe"
		}
	}
	if _, err := os.Stat(path); err != nil {
		return "", fmt.Errorf("kit-models is missing: %w", err)
	}
	return path, nil
}

// providerHome keeps a source being tried from changing the one in use.
func (e *engine) providerHome(provider string) string { return filepath.Join(e.home, provider) }
