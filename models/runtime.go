package models

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"io"
	"os"
	"os/exec"
	"slices"
	"strings"
	"sync"
	"time"
)

// Runtime is a running kit-models sidecar. Its methods are safe for
// concurrent use.
type Runtime struct {
	cmd   *exec.Cmd
	stdin io.WriteCloser
	done  chan struct{} // closed once the sidecar's output ends

	mu      sync.Mutex
	next    uint64
	pending map[uint64]chan message
}

type message struct {
	ID     uint64          `json:"id"`
	Result json.RawMessage `json:"result"`
	Error  *Error          `json:"error"`
}

// Error is a failure the sidecar reported. Code is cancelled, timeout,
// invalid, unavailable, auth, quota or agent.
type Error struct {
	Code    string `json:"code"`
	Message string `json:"message"`
}

func (e *Error) Error() string { return "models: " + e.Message }

// ErrStopped means the sidecar is no longer running.
var ErrStopped = errors.New("models: sidecar stopped")

// Start runs the sidecar executable.
func Start(executable string) (*Runtime, error) {
	cmd := exec.Command(executable)
	cmd.Stderr = os.Stderr
	stdin, err := cmd.StdinPipe()
	if err != nil {
		return nil, err
	}
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		return nil, err
	}
	if err := cmd.Start(); err != nil {
		return nil, err
	}
	r := &Runtime{cmd: cmd, stdin: stdin, done: make(chan struct{}), pending: map[uint64]chan message{}}
	go r.read(stdout)
	return r, nil
}

func (r *Runtime) read(stdout io.Reader) {
	defer close(r.done)
	lines := bufio.NewReader(stdout)
	for {
		line, err := lines.ReadBytes('\n')
		if err != nil {
			return
		}
		var m message
		if json.Unmarshal(line, &m) != nil {
			continue
		}
		r.mu.Lock()
		reply := r.pending[m.ID]
		r.mu.Unlock()
		if reply != nil {
			reply <- m
		}
	}
}

// Close cancels outstanding work and waits for the agents to stop.
func (r *Runtime) Close() error {
	r.stdin.Close()
	kill := time.AfterFunc(10*time.Second, func() { r.cmd.Process.Kill() })
	defer kill.Stop()
	<-r.done
	return r.cmd.Wait()
}

func (r *Runtime) send(request map[string]any) (uint64, chan message, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.next++
	request["id"] = r.next
	line, err := json.Marshal(request)
	if err != nil {
		return 0, nil, err
	}
	// Buffered, so that read never waits on a caller that has given up.
	reply := make(chan message, 1)
	r.pending[r.next] = reply
	if _, err := r.stdin.Write(append(line, '\n')); err != nil {
		delete(r.pending, r.next)
		return 0, nil, ErrStopped
	}
	return r.next, reply, nil
}

func (r *Runtime) forget(id uint64) {
	r.mu.Lock()
	delete(r.pending, id)
	r.mu.Unlock()
}

func (r *Runtime) call(ctx context.Context, request map[string]any, result any) error {
	id, reply, err := r.send(request)
	if err != nil {
		return err
	}
	defer r.forget(id)
	select {
	case <-ctx.Done():
		if cancel, _, err := r.send(map[string]any{"op": "cancel", "target": id}); err == nil {
			r.forget(cancel)
		}
		return ctx.Err()
	case <-r.done:
		return ErrStopped
	case m := <-reply:
		if m.Error != nil {
			return m.Error
		}
		return json.Unmarshal(m.Result, result)
	}
}

// Installed is a supported CLI found on this computer.
type Installed struct {
	Agent      string `json:"agent"`
	Executable string `json:"executable"`
	Version    string `json:"version"`
}

// Discover lists the supported CLIs on this computer.
func (r *Runtime) Discover(ctx context.Context) ([]Installed, error) {
	var out struct{ Agents []Installed }
	err := r.call(ctx, map[string]any{"op": "discover"}, &out)
	return out.Agents, err
}

// Status describes a connection's account without running a prompt.
type Status struct {
	Version string `json:"version"`
	// SignedIn is nil when the CLI cannot tell. It is about the CLI's own login; an
	// API key is only checked by using it.
	SignedIn *bool `json:"signed_in"`
}

func (r *Runtime) Status(ctx context.Context, c Connection) (Status, error) {
	var out Status
	err := r.call(ctx, map[string]any{"op": "status", "connection": c}, &out)
	return out, err
}

// Model is a model the connection's account can choose.
type Model struct {
	ID            string   `json:"id"`
	Name          string   `json:"name"`
	Efforts       []string `json:"efforts"`
	DefaultEffort string   `json:"defaultEffort"`
}

// Models lists the account's models. Claude Code has no such list, so it
// answers none.
//
// Pi also offers the services whose keys it finds in the environment, and
// using one would send mail where the user did not agree to, so [PiKey]
// connections get the chosen service's models only.
func (r *Runtime) Models(ctx context.Context, c Connection) ([]Model, error) {
	var out struct{ Models []Model }
	err := r.call(ctx, map[string]any{"op": "models", "connection": c}, &out)
	return slices.DeleteFunc(out.Models, func(m Model) bool { return !c.offers(m.ID) }), err
}

// offers reports whether a model belongs to the connection's service. Pi names
// models service/model, and without a model it picks a service by itself.
func (c Connection) offers(model string) bool {
	return c.Provider == "" || strings.HasPrefix(model, c.Provider+"/")
}

// Prompt is one request. Every prompt starts a new conversation.
type Prompt struct {
	Instructions string
	Text         string
	Model        string // empty uses the CLI's default; [PiKey] needs one
	Effort       string // empty uses the model's default
}

// Complete returns the model's whole answer.
func (r *Runtime) Complete(ctx context.Context, c Connection, p Prompt) (string, error) {
	if !c.offers(p.Model) {
		return "", errors.New("models: choose one of the service's models")
	}
	request := map[string]any{
		"op": "complete", "connection": c, "instructions": p.Instructions, "text": p.Text,
	}
	if p.Model != "" {
		request["model"] = p.Model
	}
	if p.Effort != "" {
		request["effort"] = p.Effort
	}
	var out struct{ Text string }
	err := r.call(ctx, request, &out)
	return out.Text, err
}
