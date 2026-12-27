package models

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"
)

// switches remove every tool, and keep extensions, skills and rules out of our
// prompts. CheckPi tests that a new Pi still obeys them.
var switches = []string{
	"--mode", "rpc", "--offline", "--no-approve",
	"--no-tools", "--no-mcp", "--no-extensions", "--no-skills", "--no-prompt-templates", "--no-context-files",
	// Customer mail must not stay behind in Pi's session files.
	"--no-session",
}

// process is a running Pi in RPC mode: a JSON record per line, both ways.
type process struct {
	stdin  io.Writer
	stdout *bufio.Reader
	calls  int
}

// run starts Pi for the length of talk. Instructions go through a file, as
// Windows limits a command line's length.
func (c Connection) run(ctx context.Context, timeout time.Duration, instructions string, talk func(*process) error) error {
	if err := c.prepare(); err != nil {
		return err
	}
	dir, err := os.MkdirTemp("", "kit-pi-")
	if err != nil {
		return err
	}
	defer os.RemoveAll(dir)
	args := switches
	if instructions != "" {
		file := filepath.Join(dir, "instructions.md")
		if err := os.WriteFile(file, []byte(instructions), 0o600); err != nil {
			return err
		}
		args = append(args[:len(args):len(args)], "--system-prompt", file)
	}

	limited, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	cmd := exec.CommandContext(limited, c.Executable, args...)
	hideWindow(cmd)
	cmd.Dir = dir
	cmd.Env = append(append(os.Environ(), "PI_CODING_AGENT_DIR="+c.Home, keyEnv+"="+c.Key), c.env...)
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	stdin, err := cmd.StdinPipe()
	if err != nil {
		return err
	}
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		return err
	}
	// Pi gets a moment to drop its request before it is killed. The write may
	// block, and must not hold up the kill.
	cmd.Cancel = func() error {
		go func() {
			io.WriteString(stdin, `{"type":"abort"}`+"\n")
			stdin.Close()
		}()
		return nil
	}
	cmd.WaitDelay = 2 * time.Second
	if err := cmd.Start(); err != nil {
		return fmt.Errorf("models: start Pi: %w", err)
	}

	err = talk(&process{stdin: stdin, stdout: bufio.NewReader(stdout)})
	if err == nil {
		err = limited.Err() // Pi may still settle an aborted prompt in order
	}
	// The end of its input is Pi's sign to exit.
	stdin.Close()
	late := time.AfterFunc(5*time.Second, cancel)
	defer late.Stop()
	io.Copy(io.Discard, stdout)
	cmd.Wait()

	switch {
	case err == nil:
		return nil
	case ctx.Err() != nil:
		return ctx.Err()
	case errors.Is(limited.Err(), context.DeadlineExceeded):
		return &Error{"timeout", "Pi took too long"}
	case errors.Is(err, errStopped):
		text := strings.TrimSpace(stderr.String())
		return &Error{"agent", "Pi stopped: " + text[max(0, len(text)-500):]}
	}
	return err
}

var errStopped = errors.New("models: Pi stopped")

func (p *process) send(record map[string]any) (id string, err error) {
	p.calls++
	id = fmt.Sprint(p.calls)
	record["id"] = id
	line, err := json.Marshal(record)
	if err != nil {
		return "", err
	}
	if _, err := p.stdin.Write(append(line, '\n')); err != nil {
		return "", errStopped
	}
	return id, nil
}

// next reads a record. Only responses to a command of ours have its ID.
func (p *process) next() (kind, id string, line []byte, err error) {
	line, err = p.stdout.ReadBytes('\n')
	if err != nil {
		return "", "", nil, errStopped
	}
	var head struct{ Type, ID string }
	if err := json.Unmarshal(line, &head); err != nil {
		return "", "", nil, fmt.Errorf("models: Pi's record: %w", err)
	}
	return head.Type, head.ID, line, nil
}

func decodeResponse(line []byte, data any) error {
	var response struct {
		Success bool
		Error   string
		Data    json.RawMessage
	}
	if err := json.Unmarshal(line, &response); err != nil {
		return fmt.Errorf("models: Pi's response: %w", err)
	}
	if !response.Success {
		return &Error{"agent", response.Error}
	}
	if err := json.Unmarshal(response.Data, data); err != nil {
		return fmt.Errorf("models: Pi's response: %w", err)
	}
	return nil
}

// call sends a command and reads its response into data.
func (p *process) call(command map[string]any, data any) error {
	id, err := p.send(command)
	if err != nil {
		return err
	}
	for {
		kind, of, line, err := p.next()
		if err != nil {
			return err
		}
		if kind == "response" && of == id {
			return decodeResponse(line, data)
		}
	}
}

type message struct {
	Role         string
	Content      json.RawMessage // a string in some messages that are not the model's
	StopReason   string
	ErrorMessage string
}

func (m message) text() string {
	var blocks []struct{ Type, Text string }
	json.Unmarshal(m.Content, &blocks)
	var text strings.Builder
	for _, b := range blocks {
		if b.Type == "text" {
			text.WriteString(b.Text)
		}
	}
	return text.String()
}

// prompt returns the model's last message once Pi will not go on by itself:
// before that, a failed one may be tried again.
func (p *process) prompt(text string) (message, error) {
	var last message
	id, err := p.send(map[string]any{"type": "prompt", "message": text})
	if err != nil {
		return last, err
	}
	for {
		kind, of, line, err := p.next()
		if err != nil {
			return last, err
		}
		switch {
		case kind == "response" && of == id:
			var accepted struct{ Disposition string }
			if err := decodeResponse(line, &accepted); err != nil {
				return last, err
			}
			if accepted.Disposition != "started" {
				return last, fmt.Errorf("models: Pi did not run the prompt: %q", accepted.Disposition)
			}
		case kind == "message_end":
			var event struct{ Message message }
			if err := json.Unmarshal(line, &event); err != nil {
				return last, fmt.Errorf("models: Pi's message: %w", err)
			}
			if event.Message.Role == "assistant" {
				last = event.Message
			}
		case kind == "agent_settled":
			return last, nil
		}
	}
}
