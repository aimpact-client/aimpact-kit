// Package worker deploys a prebuilt Cloudflare Worker to the user's own
// account through the Cloudflare CLI, cf.
package worker

import (
	"bytes"
	"context"
	"crypto/rand"
	"embed"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
)

//go:embed all:dist
var dist embed.FS

// GmailBuild is the built Gmail MCP Worker. Its source is in gmail-mcp, where
// `npm run build` refreshes it.
func GmailBuild() fs.FS {
	build, err := fs.Sub(dist, "dist")
	if err != nil {
		panic(err) // the path is a constant
	}
	return build
}

// GmailSecrets are the secrets the Gmail MCP Worker declares.
func GmailSecrets(clientID, clientSecret, refreshToken, authToken string) map[string]string {
	return map[string]string{
		"GOOGLE_CLIENT_ID":     clientID,
		"GOOGLE_CLIENT_SECRET": clientSecret,
		"GOOGLE_REFRESH_TOKEN": refreshToken,
		"MCP_AUTH_TOKEN":       authToken,
	}
}

// CLI is a copy of cf that the app ships. cf needs Node.js 22.19 or later.
type CLI struct {
	// Command starts cf, such as the paths of Node.js and of cf's script.
	Command []string
	// ConfigDir keeps the app's sign-in apart from a cf the user has.
	ConfigDir string
	// Env adds variables, such as CLOUDFLARE_API_TOKEN to use an API token
	// instead of a sign-in.
	Env []string
}

// Error is a failure cf reported.
type Error struct {
	Kind    string `json:"kind"`
	Message string `json:"message"`
}

func (e *Error) Error() string { return "cf: " + e.Message }

// SubdomainError means the account has never published a Worker. The user has
// to choose a workers.dev name at URL first; cf has no command for it.
type SubdomainError struct{ URL string }

func (e *SubdomainError) Error() string { return "cf: choose a workers.dev name at " + e.URL }

var onboarding = regexp.MustCompile(`https://dash\.cloudflare\.com/\S+/workers/onboarding`)

// SignIn opens the system browser and returns once the user has approved the
// app. It asks only for what a deployment needs.
func (c CLI) SignIn(ctx context.Context) error {
	// The callback flow needs one click; the device flow, cf's default, makes
	// the user copy a code.
	_, err := c.run(ctx, "", "auth", "login", "--no-device",
		"--scopes", "account:read", "--scopes", "user:read", "--scopes", "workers_scripts:write")
	return err
}

// Account is a Cloudflare account the user can deploy to.
type Account struct {
	ID   string `json:"id"`
	Name string `json:"name"`
}

// Accounts lists the accounts the sign-in reaches.
func (c CLI) Accounts(ctx context.Context) ([]Account, error) {
	out, err := c.run(ctx, "", "accounts", "list")
	if err != nil {
		return nil, err
	}
	var accounts []Account
	if err := json.Unmarshal([]byte(out), &accounts); err != nil {
		return nil, fmt.Errorf("cf: account list: %w", err)
	}
	return accounts, nil
}

// Deploy uploads build and returns the Worker's address. build is what `cf
// build` wrote to .cloudflare/output, so nothing is compiled here. cf refuses
// the deployment when a secret that the Worker declares is missing.
func (c CLI) Deploy(ctx context.Context, build fs.FS, accountID string, secrets map[string]string) (string, error) {
	if accountID == "" {
		return "", errors.New("worker: choose an account")
	}
	dir, err := os.MkdirTemp("", "kit-worker-") // readable by this user only
	if err != nil {
		return "", err
	}
	defer os.RemoveAll(dir)
	project := filepath.Join(dir, "project")
	if err := os.CopyFS(filepath.Join(project, ".cloudflare", "output"), build); err != nil {
		return "", err
	}
	// cf takes secrets only from a file. JSON, unlike .env, expands nothing.
	data, err := json.Marshal(secrets)
	if err != nil {
		return "", err
	}
	file := filepath.Join(dir, "secrets.json")
	if err := os.WriteFile(file, data, 0o600); err != nil {
		return "", err
	}
	c.Env = append(c.Env[:len(c.Env):len(c.Env)], "CI=true", "CLOUDFLARE_ACCOUNT_ID="+accountID)
	out, err := c.run(ctx, project, "deploy", "--prebuilt", "--secrets-file", file)
	if err != nil {
		return "", err
	}
	address := workersDev.FindString(out)
	if address == "" {
		return "", errors.New("worker: deployed, but cf reported no workers.dev address")
	}
	return address, nil
}

var workersDev = regexp.MustCompile(`https://[a-z0-9.-]+\.workers\.dev`)

// NewToken returns a random 32-byte bearer token for the Worker.
func NewToken() string {
	b := make([]byte, 32)
	rand.Read(b)
	return fmt.Sprintf("%x", b)
}

// run returns everything cf printed, progress included.
func (c CLI) run(ctx context.Context, dir string, args ...string) (string, error) {
	if len(c.Command) == 0 || c.ConfigDir == "" {
		return "", errors.New("worker: CLI needs Command and ConfigDir")
	}
	cmd := exec.CommandContext(ctx, c.Command[0], append(c.Command[1:len(c.Command):len(c.Command)], args...)...)
	cmd.Dir = dir
	// An inherited token or endpoint would deploy to somebody else's account.
	for _, v := range os.Environ() {
		if !strings.HasPrefix(v, "CLOUDFLARE_") && !strings.HasPrefix(v, "CF_") {
			cmd.Env = append(cmd.Env, v)
		}
	}
	cmd.Env = append(cmd.Env, "XDG_CONFIG_HOME="+c.ConfigDir, "CF_SEND_TELEMETRY=false", "NO_COLOR=1")
	cmd.Env = append(cmd.Env, c.Env...)
	var stdout, stderr bytes.Buffer
	cmd.Stdout, cmd.Stderr = &stdout, &stderr
	err := cmd.Run()
	if err == nil {
		if args[0] == "deploy" {
			return stdout.String() + stderr.String(), nil
		}
		return stdout.String(), nil
	}
	if ctx.Err() != nil {
		return "", ctx.Err()
	}
	if url := onboarding.FindString(stderr.String()); url != "" {
		return "", &SubdomainError{URL: url}
	}
	for line := range strings.Lines(stderr.String()) {
		var failure struct{ Error *Error }
		if json.Unmarshal([]byte(line), &failure) == nil && failure.Error != nil {
			return "", failure.Error
		}
	}
	return "", fmt.Errorf("cf %s: %w", args[0], err)
}
