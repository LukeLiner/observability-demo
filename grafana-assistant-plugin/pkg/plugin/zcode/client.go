package zcode

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"sync"
	"time"
)

// Client drives a single ZCode CLI "agent-server" process over stdio NDJSON.
type Client struct {
	cmd   *exec.Cmd // nil for in-memory (test) clients
	stdin io.Writer

	writeMu sync.Mutex

	pendingMu sync.Mutex
	pending   map[string]chan *Message

	// notifications receives "session/event" frames and other unsolicited
	// notifications from the server.
	notifications chan *Message

	closeOnce sync.Once
	done      chan struct{}
	stop      chan struct{}

	// stderrPath is the temp file capturing the child's stderr. Kept separate
	// from stdout so protocol frames stay clean. Startup/crash
	// diagnostics remain inspectable until Close.
	stderrPath string
}

// StartOptions configures Client.Start.
type StartOptions struct {
	CmdPath string   // path to zcode CLI (or "zcode" on PATH)
	Args    []string // extra args before "agent-server"
	Env     []string // full env for the child (defaults to os.Environ())
	Dir     string   // working directory
}

// Start launches the CLI in agent-server mode and begins the read loop.
func Start(ctx context.Context, opts StartOptions) (*Client, error) {
	args := append([]string{}, opts.Args...)
	args = append(args, "agent-server")

	cmd := exec.CommandContext(ctx, opts.CmdPath, args...)
	cmd.Dir = opts.Dir
	if opts.Env != nil {
		cmd.Env = opts.Env
	} else {
		cmd.Env = os.Environ()
	}

	stdin, err := cmd.StdinPipe()
	if err != nil {
		return nil, fmt.Errorf("zcode stdin pipe: %w", err)
	}
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		return nil, fmt.Errorf("zcode stdout pipe: %w", err)
	}

	// Capture the child's stderr to a temp file (kept separate from stdout so
	// protocol frames stay clean). If the process crashes at startup this is the
	// only trace of why.
	stderrFile, err := os.CreateTemp("", "zcode-agent-stderr-*.log")
	if err != nil {
		return nil, fmt.Errorf("zcode stderr temp: %w", err)
	}
	stderrPath := stderrFile.Name()
	cmd.Stderr = stderrFile

	if err := cmd.Start(); err != nil {
		_ = stderrFile.Close()
		_ = os.Remove(stderrPath)
		return nil, fmt.Errorf("zcode start: %w", err)
	}

	_ = stderrFile.Close() // the child now owns its copy
	c := newClient(stdin, stdout)
	c.cmd = cmd
	c.stderrPath = stderrPath
	return c, nil
}

// newClient constructs a client over arbitrary streams (also used by tests).
func newClient(stdin io.Writer, stdout io.Reader) *Client {
	c := &Client{
		stdin:         stdin,
		pending:       make(map[string]chan *Message),
		notifications: make(chan *Message, 256),
		done:          make(chan struct{}),
		stop:          make(chan struct{}),
	}
	go c.readLoop(stdout)
	return c
}

// readLoop reads NDJSON frames from stdout and dispatches responses to pending
// requests and notifications to the notifications channel.
func (c *Client) readLoop(r io.Reader) {
	defer close(c.done)
	defer close(c.notifications)
	reader := bufio.NewReaderSize(r, 64*1024)
	for {
		line, err := reader.ReadBytes('\n')
		if len(line) > 0 {
			var msg Message
			if uerr := json.Unmarshal(line, &msg); uerr == nil {
				c.dispatch(&msg)
			}
		}
		if err != nil {
			return
		}
	}
}

// dispatch routes a frame to a pending request, a server-initiated request, or
// the notification channel.
func (c *Client) dispatch(msg *Message) {
	// Frames with an id target a pending request (response) or, when no pending
	// request matches, are requests initiated by the server on the client side.
	if len(msg.ID) > 0 {
		id := string(msg.ID)
		c.pendingMu.Lock()
		ch, ok := c.pending[id]
		if ok {
			delete(c.pending, id)
		}
		c.pendingMu.Unlock()
		if ok {
			ch <- msg
			return
		}
		// No matching pending request and it carries a method: this is a reverse
		// RPC from the agent (e.g. session/requestRuntimePreferences,
		// interaction/requestPermission). Answer it or the turn blocks forever.
		if msg.Method != "" {
			c.respondToServerRequest(msg)
		}
		return
	}
	// Notification frames (no id) go to the notifications channel.
	if msg.Method != "" {
		select {
		case c.notifications <- msg:
		case <-c.stop:
			// Backpressure preserves turn.completed/failed even on a slow SSE
			// connection. Close unblocks the reader if the consumer exits.
		}
	}
}

// respondToServerRequest answers requests initiated by the agent (server side)
// during a turn. The responses are chosen to keep a headless Grafana flow
// unblocked: native search/memory preferences, auto-allow tool permissions, and
// decline user-input questions (the agent falls back to its own judgment).
func (c *Client) respondToServerRequest(msg *Message) {
	var result any
	var rpcErr *RPCError

	switch msg.Method {
	case "session/requestRuntimePreferences":
		result = map[string]any{
			"nativeSearchEnhancementsEnabled":      true,
			"memoryEnabled":                        false,
			"askUserQuestionAutoResolutionEnabled": true,
			"modelContextBudgetStrategy":           "preflight-v1",
		}
	case "interaction/requestPermission":
		result = map[string]any{"decision": "allow"}
	case "interaction/requestUserInput":
		result = map[string]any{"action": "decline"}
	default:
		rpcErr = &RPCError{Code: -32601, Message: "method not found: " + msg.Method}
	}

	resp := Message{ID: msg.ID}
	if rpcErr != nil {
		resp.Error = rpcErr
	} else {
		raw, err := json.Marshal(result)
		if err != nil {
			resp.Error = &RPCError{Code: -32603, Message: "internal error"}
		} else {
			resp.Result = raw
		}
	}
	_ = c.writeFrame(resp)
}

// Request sends a request frame and waits for the matching response/error.
func (c *Client) Request(ctx context.Context, method string, params any) (*Message, error) {
	// The id is a JSON string; we key pending requests by its JSON-encoded form
	// (including quotes) so it matches the echoed msg.ID raw bytes exactly.
	jsonID := fmt.Sprintf("%q", fmt.Sprintf("gfa-%d", time.Now().UnixNano()))

	paramsRaw, err := json.Marshal(params)
	if err != nil {
		return nil, fmt.Errorf("marshal params: %w", err)
	}

	ch := make(chan *Message, 1)
	c.pendingMu.Lock()
	c.pending[jsonID] = ch
	c.pendingMu.Unlock()

	frame := Message{ID: json.RawMessage(jsonID), Method: method, Params: paramsRaw}
	if err := c.writeFrame(frame); err != nil {
		c.pendingMu.Lock()
		delete(c.pending, jsonID)
		c.pendingMu.Unlock()
		return nil, err
	}

	select {
	case <-ctx.Done():
		c.pendingMu.Lock()
		delete(c.pending, jsonID)
		c.pendingMu.Unlock()
		return nil, ctx.Err()
	case <-c.done:
		// The read loop exited (child process terminated) before it could answer
		// this request. Surface the captured stderr instead of hanging until the
		// context deadline.
		c.pendingMu.Lock()
		delete(c.pending, jsonID)
		c.pendingMu.Unlock()
		return nil, fmt.Errorf("zcode process exited before responding to %s; stderr: %s", method, c.Stderr())
	case resp := <-ch:
		if resp.Error != nil {
			return nil, fmt.Errorf("zcode rpc error %d: %s", resp.Error.Code, resp.Error.Message)
		}
		return resp, nil
	}
}

// Stderr returns the child process's captured stderr (best-effort; most useful
// after the process has exited).
func (c *Client) Stderr() string {
	if c.stderrPath == "" {
		return ""
	}
	data, err := os.ReadFile(c.stderrPath)
	if err != nil {
		return ""
	}
	return string(data)
}

// writeFrame serializes and writes a single NDJSON frame.
func (c *Client) writeFrame(msg Message) error {
	data, err := json.Marshal(msg)
	if err != nil {
		return err
	}
	data = append(data, '\n')
	c.writeMu.Lock()
	defer c.writeMu.Unlock()
	_, err = c.stdin.Write(data)
	return err
}

// Notifications returns the channel of incoming notification frames.
func (c *Client) Notifications() <-chan *Message {
	return c.notifications
}

// Close terminates the child process (if any) and releases resources.
func (c *Client) Close() error {
	var err error
	c.closeOnce.Do(func() {
		close(c.stop)
		if c.cmd == nil {
			return
		}
		if c.cmd.Process != nil {
			_ = c.cmd.Process.Kill()
		}
		err = c.cmd.Wait()
		_ = os.Remove(c.stderrPath)
	})
	return err
}

// Wait blocks until the read loop exits (process terminated).
func (c *Client) Wait() {
	<-c.done
}

// ErrClosed is returned when operating on a closed client.
var ErrClosed = errors.New("zcode client closed")
