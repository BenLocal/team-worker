// Package appserver manages per-agent Codex app-server processes over stdio
// JSON-RPC 2.0. Each agent gets its own isolated app-server process with its
// own TEAM_WORKER_* environment and working directory, avoiding shared-daemon
// identity bleed.
package appserver

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"time"
	"unicode/utf8"

	"github.com/benlocal/team-worker/internal/sysproc"
	"github.com/benlocal/team-worker/internal/transcript"
)

const (
	// ActivityWorking means a Codex turn is currently running.
	ActivityWorking = "working"
	// ActivityWaiting means the thread is idle and ready for the next turn.
	ActivityWaiting = "waiting"
	// ActivityBlocked means Codex requested interactive approval or user input.
	ActivityBlocked = "blocked"

	maxBufferBytes = 256 << 10
	// maxStdoutLine and maxStderrLine bound one buffered line; longer lines are dropped.
	maxStdoutLine = 8 << 20
	maxStderrLine = 1 << 20
	// outputDrainTimeout bounds how long waitLoop waits for buffered output after exit.
	outputDrainTimeout = 2 * time.Second
	subBufSize         = 128
)

// rpcTimeout bounds one JSON-RPC exchange with app-server; a var so tests can shorten it.
var rpcTimeout = 60 * time.Second

// Event is pushed to live stream subscribers (such as the web board).
type Event struct {
	Type      string         `json:"type"`           // "output", "status", "error", "message", "item_start", "item_delta", "item_done"
	Data      string         `json:"data,omitempty"` // incremental log/text output or content
	Role      string         `json:"role,omitempty"` // user, assistant, tool, system, error
	Kind      string         `json:"kind,omitempty"` // prompt, steer, agentMessage, commandExecution, fileChange, mcpToolCall, instructionsSync, error
	TurnID    string         `json:"turnId,omitempty"`
	ItemID    string         `json:"itemId,omitempty"`
	Metadata  map[string]any `json:"metadata,omitempty"`
	Activity  string         `json:"activity,omitempty"` // working, waiting, blocked
	Action    string         `json:"action,omitempty"`
	Alive     *bool          `json:"alive,omitempty"`
	ThreadID  string         `json:"threadId,omitempty"`
	Timestamp string         `json:"timestamp,omitempty"`
}

// StatusSnapshot describes the current state of an app-server instance.
type StatusSnapshot struct {
	Alive    bool   `json:"alive"`
	Activity string `json:"activity"`
	Action   string `json:"action,omitempty"`
	ThreadID string `json:"threadId"`
	PID      int    `json:"pid"`
}

// StartConfig configures one agent's app-server process.
type StartConfig struct {
	Team                  string
	Agent                 string
	Key                   string
	RunID                 string
	Command               []string
	Cwd                   string
	Env                   []string
	DeveloperInstructions string
	Prompt                string
	ResumeThreadID        string
	SkipPermissions       bool
	LogPath               string
	Transcripts           *transcript.Store

	OnThread   func(threadID string)
	OnActivity func(activity string)
	OnExit     func(exitCode int, intentional bool)
}

// Manager owns all live Codex app-server instances inside team-workerd.
type Manager struct {
	mu        sync.RWMutex
	instances map[string]*Instance
}

// NewManager creates an empty app-server manager.
func NewManager() *Manager {
	return &Manager{instances: map[string]*Instance{}}
}

// Start launches a new isolated codex app-server process, performs the
// initialize handshake, starts or resumes a thread, and submits the initial
// prompt if non-empty.
func (m *Manager) Start(ctx context.Context, cfg StartConfig) (*Instance, error) {
	if cfg.Key == "" {
		return nil, errors.New("app-server key is required")
	}
	parsed, err := ParseCommand(cfg.Command)
	if err != nil {
		return nil, err
	}
	if cfg.LogPath != "" {
		if err := os.MkdirAll(filepath.Dir(cfg.LogPath), 0o700); err != nil {
			return nil, fmt.Errorf("create agent log dir: %w", err)
		}
	}

	cmd := exec.Command(parsed.Bin, parsed.ServerArgs...)
	cmd.Dir = cfg.Cwd
	cmd.Env = cfg.Env
	cmd.SysProcAttr = sysproc.Detached()

	stdin, err := cmd.StdinPipe()
	if err != nil {
		return nil, fmt.Errorf("open app-server stdin: %w", err)
	}
	// Own the stdout/stderr pipes instead of using StdoutPipe: cmd.Wait would
	// close those read ends as soon as the process exits, dropping output the
	// read loops have not consumed yet.
	var parentFiles, childFiles []*os.File
	closeFiles := func(files []*os.File) {
		for _, f := range files {
			_ = f.Close()
		}
	}
	fail := func(err error) (*Instance, error) {
		_ = stdin.Close()
		closeFiles(parentFiles)
		closeFiles(childFiles)
		return nil, err
	}
	stdout, stdoutW, err := os.Pipe()
	if err != nil {
		return fail(fmt.Errorf("open app-server stdout: %w", err))
	}
	parentFiles, childFiles = append(parentFiles, stdout), append(childFiles, stdoutW)
	stderr, stderrW, err := os.Pipe()
	if err != nil {
		return fail(fmt.Errorf("open app-server stderr: %w", err))
	}
	parentFiles, childFiles = append(parentFiles, stderr), append(childFiles, stderrW)
	cmd.Stdout, cmd.Stderr = stdoutW, stderrW

	var logFile *os.File
	if cfg.LogPath != "" {
		logFile, err = os.OpenFile(cfg.LogPath, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o600)
		if err != nil {
			return fail(fmt.Errorf("open agent log: %w", err))
		}
	}

	if err := cmd.Start(); err != nil {
		if logFile != nil {
			_ = logFile.Close()
		}
		return fail(fmt.Errorf("start codex app-server: %w", err))
	}
	// The child holds its own copies of the write ends; closing ours lets the
	// read loops see EOF once the child (and anything inheriting them) exits.
	closeFiles(childFiles)

	team, agentName := cfg.Team, cfg.Agent
	if team == "" && agentName == "" {
		team, agentName, _ = strings.Cut(cfg.Key, "/")
	}
	inst := &Instance{
		mgr:             m,
		team:            team,
		agent:           agentName,
		key:             cfg.Key,
		runID:           cfg.RunID,
		cwd:             cfg.Cwd,
		model:           parsed.Model,
		instructions:    cfg.DeveloperInstructions,
		pid:             cmd.Process.Pid,
		cmd:             cmd,
		stdin:           stdin,
		encoder:         json.NewEncoder(stdin),
		logFile:         logFile,
		logPath:         cfg.LogPath,
		transcripts:     cfg.Transcripts,
		skipPermissions: cfg.SkipPermissions,
		onThread:        cfg.OnThread,
		onActivity:      cfg.OnActivity,
		onExit:          cfg.OnExit,
		pending:         map[int64]chan rpcResponse{},
		subs:            map[chan Event]struct{}{},
		itemText:        map[string]*strings.Builder{},
		itemMeta:        map[string]map[string]any{},
		done:            make(chan struct{}),
		activity:        ActivityWaiting,
		outputs:         parentFiles,
	}

	inst.readers.Add(2)
	go func() {
		defer inst.readers.Done()
		inst.readLoop(stdout)
	}()
	go func() {
		defer inst.readers.Done()
		inst.readStderr(stderr)
	}()
	go inst.waitLoop()

	initCtx, cancel := context.WithTimeout(ctx, rpcTimeout)
	defer cancel()

	if err := inst.handshake(initCtx, cfg, parsed.Model); err != nil {
		_ = inst.Stop()
		return nil, err
	}
	if strings.TrimSpace(cfg.Prompt) != "" {
		turnCtx, turnCancel := context.WithTimeout(ctx, rpcTimeout)
		err := inst.SendMessage(turnCtx, cfg.Prompt)
		turnCancel()
		if err != nil {
			_ = inst.Stop()
			return nil, fmt.Errorf("start initial turn: %w", err)
		}
	}

	// Publish under m.mu so waitLoop either observes started=true and
	// reports OnExit, or exited first so Start returns an error instead.
	m.mu.Lock()
	if inst.exited.Load() {
		m.mu.Unlock()
		return nil, fmt.Errorf("codex app-server exited during startup")
	}
	inst.started.Store(true)
	prev := m.instances[cfg.Key]
	m.instances[cfg.Key] = inst
	m.mu.Unlock()
	if prev != nil && prev != inst {
		_ = prev.Stop()
	}

	if cfg.OnThread != nil && inst.ThreadID() != "" {
		cfg.OnThread(inst.ThreadID())
	}

	return inst, nil
}

// Get returns the active instance for key, if any.
func (m *Manager) Get(key string) (*Instance, bool) {
	m.mu.RLock()
	inst, ok := m.instances[key]
	m.mu.RUnlock()
	return inst, ok
}

// Alive reports whether key (and optional runID) has a running app-server.
func (m *Manager) Alive(key, runID string) bool {
	inst, ok := m.Get(key)
	if !ok {
		return false
	}
	if runID != "" && inst.runID != runID {
		return false
	}
	return inst.Alive()
}

// Stop terminates the instance for key (matching runID if non-empty).
func (m *Manager) Stop(key, runID string) error {
	m.mu.RLock()
	inst := m.instances[key]
	m.mu.RUnlock()
	if inst == nil {
		return nil
	}
	if runID != "" && inst.runID != runID {
		return nil
	}
	return inst.Stop()
}

// Close stops all managed app-server processes.
func (m *Manager) Close() {
	m.mu.RLock()
	all := make([]*Instance, 0, len(m.instances))
	for _, inst := range m.instances {
		all = append(all, inst)
	}
	m.mu.RUnlock()
	for _, inst := range all {
		_ = inst.Stop()
	}
}

// SendMessage sends text to an agent's active app-server thread.
func (m *Manager) SendMessage(ctx context.Context, key, runID, text string) error {
	_, err := m.SendMessageWithMode(ctx, key, runID, text)
	return err
}

type DeliveryMode string

const (
	DeliveryStart DeliveryMode = "turn/start"
	DeliverySteer DeliveryMode = "turn/steer"
)

// SendMessageWithMode reports which RPC accepted the message.
func (m *Manager) SendMessageWithMode(ctx context.Context, key, runID, text string) (DeliveryMode, error) {
	inst, ok := m.Get(key)
	if !ok {
		return "", fmt.Errorf("agent %q has no active app-server", key)
	}
	if runID != "" && inst.runID != runID {
		return "", fmt.Errorf("agent %q run id changed", key)
	}
	return inst.sendMessage(ctx, text)
}

// Interrupt cancels the agent's currently running turn, if any.
func (m *Manager) Interrupt(ctx context.Context, key, runID string) error {
	inst, ok := m.Get(key)
	if !ok {
		return fmt.Errorf("agent %q has no active app-server", key)
	}
	if runID != "" && inst.runID != runID {
		return fmt.Errorf("agent %q run id changed", key)
	}
	return inst.Interrupt(ctx)
}

// Screen returns the recent formatted output for key from memory if running.
func (m *Manager) Screen(key string, historyLines int) (string, bool) {
	inst, ok := m.Get(key)
	if !ok {
		return "", false
	}
	return inst.Screen(historyLines), true
}

// UpdateInstructions syncs new per-session developerInstructions to a running
// app-server agent. If a turn is in progress, the update is queued and applied
// automatically when the turn completes.
func (m *Manager) UpdateInstructions(ctx context.Context, key, instructions string) error {
	inst, ok := m.Get(key)
	if !ok {
		return nil
	}
	return inst.UpdateInstructions(ctx, instructions)
}

// Subscribe attaches a live stream listener to key.
func (m *Manager) Subscribe(key string) (string, StatusSnapshot, <-chan Event, func(), bool) {
	inst, ok := m.Get(key)
	if !ok {
		return "", StatusSnapshot{}, nil, nil, false
	}
	history, status, ch, cancel := inst.Subscribe()
	return history, status, ch, cancel, true
}

// Instance is a single running codex app-server process for one agent.
type Instance struct {
	mgr             *Manager
	team            string
	agent           string
	key             string
	runID           string
	cwd             string
	model           string
	pid             int
	cmd             *exec.Cmd
	stdin           io.WriteCloser
	encoder         *json.Encoder
	writeMu         sync.Mutex
	logFile         *os.File
	logPath         string
	transcripts     *transcript.Store
	skipPermissions bool
	onThread        func(threadID string)
	onActivity      func(activity string)
	onExit          func(exitCode int, intentional bool)

	nextID      atomic.Int64
	started     atomic.Bool
	intentional atomic.Bool
	exited      atomic.Bool
	done        chan struct{}
	// readers tracks readLoop and readStderr; outputs are the read ends they
	// consume, closed by waitLoop.
	readers sync.WaitGroup
	outputs []*os.File

	// instMu serializes applyInstructions.
	instMu              sync.Mutex
	mu                  sync.Mutex
	threadID            string
	activeTurnID        string
	previousUsage       *usageCounts // written by the notification reader
	completedTurns      map[string]struct{}
	activity            string
	action              string
	instructions        string
	pendingInstructions string
	hasPendingInst      bool
	buf                 []byte
	pending             map[int64]chan rpcResponse
	subs                map[chan Event]struct{}
	itemText            map[string]*strings.Builder
	itemMeta            map[string]map[string]any
}

type rpcMessage struct {
	ID     json.RawMessage `json:"id"`
	Method string          `json:"method"`
	Result json.RawMessage `json:"result"`
	Error  json.RawMessage `json:"error"`
	Params json.RawMessage `json:"params"`
}

type rpcResponse struct {
	Result json.RawMessage
	Error  json.RawMessage
}

// PID returns the OS process ID of the app-server process.
func (i *Instance) PID() int { return i.pid }

// RunID returns the team-worker run ID associated with this instance.
func (i *Instance) RunID() string { return i.runID }

// Alive reports whether the app-server process is still running.
func (i *Instance) Alive() bool { return !i.exited.Load() }

// ThreadID returns the Codex thread ID.
func (i *Instance) ThreadID() string {
	i.mu.Lock()
	defer i.mu.Unlock()
	return i.threadID
}

// Status returns a snapshot of the instance's current state.
func (i *Instance) Status() StatusSnapshot {
	i.mu.Lock()
	defer i.mu.Unlock()
	return StatusSnapshot{
		Alive:    !i.exited.Load(),
		Activity: i.activity,
		Action:   i.action,
		ThreadID: i.threadID,
		PID:      i.pid,
	}
}

// ActiveTurn returns the in-flight turn if the caller is still on this run.
func (i *Instance) ActiveTurn() string {
	i.mu.Lock()
	defer i.mu.Unlock()
	if !i.Alive() {
		return ""
	}
	return i.activeTurnID
}

func (i *Instance) handshake(ctx context.Context, cfg StartConfig, modelName string) error {
	initParams := map[string]any{
		"clientInfo": map[string]string{
			"name":    "codex",
			"version": "1",
		},
	}
	if err := i.call(ctx, "initialize", initParams, nil); err != nil {
		return fmt.Errorf("app-server initialize: %w", err)
	}
	if err := i.notify("initialized", map[string]any{}); err != nil {
		return fmt.Errorf("app-server initialized notification: %w", err)
	}

	threadParams := i.buildThreadParams(cfg.DeveloperInstructions)

	method := "thread/start"
	if cfg.ResumeThreadID != "" {
		method = "thread/resume"
		threadParams["threadId"] = cfg.ResumeThreadID
		threadParams["excludeTurns"] = true
	} else {
		threadParams["ephemeral"] = false
	}

	var resp struct {
		Thread struct {
			ID string `json:"id"`
		} `json:"thread"`
	}
	if err := i.call(ctx, method, threadParams, &resp); err != nil {
		return fmt.Errorf("app-server %s: %w", method, err)
	}
	if resp.Thread.ID == "" {
		return fmt.Errorf("app-server %s returned empty thread id", method)
	}

	i.mu.Lock()
	i.threadID = resp.Thread.ID
	i.instructions = cfg.DeveloperInstructions
	i.mu.Unlock()

	if i.transcripts != nil {
		_ = i.transcripts.UpsertSession(context.Background(), transcript.Session{
			Team:         i.team,
			Agent:        i.agent,
			RunID:        i.runID,
			ThreadID:     resp.Thread.ID,
			Model:        i.model,
			Cwd:          i.cwd,
			Instructions: cfg.DeveloperInstructions,
		})
	}

	if cfg.ResumeThreadID != "" {
		i.appendOutput(fmt.Sprintf("[app-server] resumed thread %s\n", resp.Thread.ID))
	} else {
		i.appendOutput(fmt.Sprintf("[app-server] started thread %s\n", resp.Thread.ID))
	}
	return nil
}

func (i *Instance) buildThreadParams(instructions string) map[string]any {
	params := map[string]any{
		"cwd": i.cwd,
	}
	if i.skipPermissions {
		params["approvalPolicy"] = "never"
		params["sandbox"] = "danger-full-access"
	} else {
		params["approvalPolicy"] = "on-request"
		params["sandbox"] = "workspace-write"
	}
	if i.model != "" {
		params["model"] = i.model
	}
	if strings.TrimSpace(instructions) != "" {
		params["developerInstructions"] = instructions
	}
	return params
}

// UpdateInstructions updates the thread's developerInstructions. When a turn
// is currently running, the new instructions are queued and applied as soon as
// that turn completes so in-flight work is not disrupted.
func (i *Instance) UpdateInstructions(ctx context.Context, instructions string) error {
	if !i.Alive() {
		return nil
	}
	i.mu.Lock()
	if i.instructions == instructions && !i.hasPendingInst {
		i.mu.Unlock()
		return nil
	}
	// The pending value is the newest wanted state; whoever applies next
	// applies it, so an older update can never land after a newer one.
	i.pendingInstructions = instructions
	i.hasPendingInst = true
	i.mu.Unlock()
	return i.applyInstructions(ctx)
}

// applyInstructions applies the newest pending instructions to the thread.
// Calls are serialized, and nothing is applied while a turn runs: the turn's
// completion applies them instead.
func (i *Instance) applyInstructions(ctx context.Context) error {
	i.instMu.Lock()
	defer i.instMu.Unlock()
	i.mu.Lock()
	threadID, instructions := i.threadID, i.pendingInstructions
	if !i.hasPendingInst || threadID == "" || i.activeTurnID != "" {
		i.mu.Unlock()
		return nil
	}
	if instructions == i.instructions {
		i.pendingInstructions, i.hasPendingInst = "", false
		i.mu.Unlock()
		return nil
	}
	i.mu.Unlock()
	params := i.buildThreadParams(instructions)
	params["threadId"] = threadID
	params["excludeTurns"] = true
	callCtx, cancel := context.WithTimeout(ctx, rpcTimeout)
	defer cancel()
	if err := i.call(callCtx, "thread/resume", params, nil); err != nil {
		return fmt.Errorf("sync developerInstructions: %w", err)
	}
	i.mu.Lock()
	i.instructions = instructions
	if i.hasPendingInst && i.pendingInstructions == instructions {
		i.pendingInstructions = ""
		i.hasPendingInst = false
	}
	i.mu.Unlock()

	i.appendOutput("[app-server] synced session developerInstructions\n")
	i.broadcast(Event{
		Type:      "message",
		Role:      "system",
		Kind:      "instructionsSync",
		Data:      "Session instructions synchronized",
		ThreadID:  threadID,
		Timestamp: time.Now().UTC().Format(time.RFC3339),
	})
	if i.transcripts != nil {
		_ = i.transcripts.UpdateInstructions(context.Background(), i.team, i.agent, i.runID, instructions)
		_ = i.transcripts.AppendMessage(context.Background(), transcript.Message{
			Team:     i.team,
			Agent:    i.agent,
			RunID:    i.runID,
			ThreadID: threadID,
			Role:     "system",
			Kind:     "instructionsSync",
			Content:  instructions,
		})
	}
	return nil
}

// SendMessage submits text to the thread. If a turn is currently running, it
// tries turn/steer first and falls back to turn/start if the turn just ended.
func (i *Instance) SendMessage(ctx context.Context, text string) error {
	_, err := i.sendMessage(ctx, text)
	return err
}

func (i *Instance) sendMessage(ctx context.Context, text string) (DeliveryMode, error) {
	if !i.Alive() {
		return "", errors.New("codex app-server is not running")
	}
	// Bound the whole send (steer plus a possible turn/start fallback) so a
	// hung app-server cannot block callers such as the deliverer or nudger.
	ctx, cancel := context.WithTimeout(ctx, rpcTimeout)
	defer cancel()
	i.mu.Lock()
	threadID := i.threadID
	turnID := i.activeTurnID
	i.mu.Unlock()
	if threadID == "" {
		return "", errors.New("codex app-server thread is not initialized")
	}
	input := []map[string]string{{"type": "text", "text": text}}

	if turnID != "" {
		err := i.call(ctx, "turn/steer", map[string]any{
			"threadId":       threadID,
			"expectedTurnId": turnID,
			"input":          input,
		}, nil)
		if err == nil {
			i.appendOutput(fmt.Sprintf("\n[steer] %s\n", truncateForLog(text, 400)))
			i.broadcast(Event{
				Type:      "message",
				Role:      "user",
				Kind:      "steer",
				Data:      text,
				ThreadID:  threadID,
				TurnID:    turnID,
				Timestamp: time.Now().UTC().Format(time.RFC3339),
			})
			i.recordMessage(transcript.Message{
				ThreadID: threadID, TurnID: turnID, Role: "user", Kind: "steer", Content: text,
			})
			return DeliverySteer, nil
		}
		if ctx.Err() != nil {
			return "", err
		}
		// If the turn finished right before steer landed, fall through to turn/start.
	}

	var resp struct {
		Turn struct {
			ID string `json:"id"`
		} `json:"turn"`
	}
	if err := i.call(ctx, "turn/start", map[string]any{
		"threadId": threadID,
		"input":    input,
	}, &resp); err != nil {
		return "", err
	}
	i.broadcast(Event{
		Type:      "message",
		Role:      "user",
		Kind:      "prompt",
		Data:      text,
		ThreadID:  threadID,
		TurnID:    resp.Turn.ID,
		Timestamp: time.Now().UTC().Format(time.RFC3339),
	})
	i.recordMessage(transcript.Message{
		ThreadID: threadID, TurnID: resp.Turn.ID, Role: "user", Kind: "prompt", Content: text,
	})
	if resp.Turn.ID != "" {
		i.setTurnStarted(resp.Turn.ID)
	}
	return DeliveryStart, nil
}

// Interrupt cancels the active turn if one is in progress.
func (i *Instance) Interrupt(ctx context.Context) error {
	if !i.Alive() {
		return errors.New("codex app-server is not running")
	}
	ctx, cancel := context.WithTimeout(ctx, rpcTimeout)
	defer cancel()
	i.mu.Lock()
	threadID := i.threadID
	turnID := i.activeTurnID
	i.mu.Unlock()
	if threadID == "" || turnID == "" {
		return nil
	}
	i.appendOutput("\n[app-server] interrupting current turn...\n")
	return i.call(ctx, "turn/interrupt", map[string]any{
		"threadId": threadID,
		"turnId":   turnID,
	}, nil)
}

// Stop shuts down the app-server process cleanly.
func (i *Instance) Stop() error {
	i.intentional.Store(true)
	i.writeMu.Lock()
	_ = i.stdin.Close()
	i.writeMu.Unlock()

	select {
	case <-i.done:
		return nil
	case <-time.After(2 * time.Second):
	}
	if i.pid > 1 {
		_ = sysproc.TerminateGroup(i.pid)
	}
	select {
	case <-i.done:
		return nil
	case <-time.After(3 * time.Second):
		// Kill the whole group: the process was started in its own session,
		// and its children may hold the output pipes open.
		if i.pid > 1 {
			_ = sysproc.KillGroup(i.pid)
		} else if i.cmd.Process != nil {
			_ = i.cmd.Process.Kill()
		}
		<-i.done
		return nil
	}
}

// Screen returns the tail of the in-memory formatted output buffer.
func (i *Instance) Screen(historyLines int) string {
	i.mu.Lock()
	text := string(i.buf)
	i.mu.Unlock()
	lines := strings.Split(text, "\n")
	h := max(historyLines, 0)
	if len(lines) > 50 && len(lines)-50 > h {
		lines = lines[len(lines)-50-h:]
	}
	return strings.Join(lines, "\n")
}

// Subscribe returns the buffered history, current status, a channel for live
// events, and a cancel function to unsubscribe.
func (i *Instance) Subscribe() (string, StatusSnapshot, <-chan Event, func()) {
	ch := make(chan Event, subBufSize)
	i.mu.Lock()
	history := string(i.buf)
	status := StatusSnapshot{
		Alive:    !i.exited.Load(),
		Activity: i.activity,
		Action:   i.action,
		ThreadID: i.threadID,
		PID:      i.pid,
	}
	if !i.exited.Load() {
		i.subs[ch] = struct{}{}
	} else {
		close(ch)
	}
	i.mu.Unlock()

	cancel := func() {
		i.mu.Lock()
		if _, ok := i.subs[ch]; ok {
			delete(i.subs, ch)
			close(ch)
		}
		i.mu.Unlock()
	}
	return history, status, ch, cancel
}

func (i *Instance) call(ctx context.Context, method string, params, out any) error {
	id := i.nextID.Add(1)
	ch := make(chan rpcResponse, 1)
	i.mu.Lock()
	if i.exited.Load() {
		i.mu.Unlock()
		return errors.New("codex app-server has exited")
	}
	i.pending[id] = ch
	i.mu.Unlock()

	defer func() {
		i.mu.Lock()
		delete(i.pending, id)
		i.mu.Unlock()
	}()

	req := map[string]any{
		"jsonrpc": "2.0",
		"id":      id,
		"method":  method,
		"params":  params,
	}
	i.writeMu.Lock()
	err := i.encoder.Encode(req)
	i.writeMu.Unlock()
	if err != nil {
		return fmt.Errorf("send %s: %w", method, err)
	}

	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-i.done:
		return errors.New("codex app-server closed before responding")
	case resp, ok := <-ch:
		if !ok {
			return errors.New("codex app-server closed before responding")
		}
		if len(resp.Error) != 0 && string(resp.Error) != "null" {
			return fmt.Errorf("app-server %s error: %s", method, string(resp.Error))
		}
		if out != nil && len(resp.Result) > 0 {
			if err := json.Unmarshal(resp.Result, out); err != nil {
				return fmt.Errorf("decode %s result: %w", method, err)
			}
		}
		return nil
	}
}

func (i *Instance) notify(method string, params any) error {
	req := map[string]any{
		"jsonrpc": "2.0",
		"method":  method,
		"params":  params,
	}
	i.writeMu.Lock()
	err := i.encoder.Encode(req)
	i.writeMu.Unlock()
	return err
}

func (i *Instance) respondServerRequest(id json.RawMessage, result any) {
	msg := map[string]any{
		"jsonrpc": "2.0",
		"id":      id,
		"result":  result,
	}
	i.writeMu.Lock()
	_ = i.encoder.Encode(msg)
	i.writeMu.Unlock()
}

func (i *Instance) readLoop(r io.Reader) {
	err := readLines(r, maxStdoutLine, func(line []byte) {
		if len(line) == 0 {
			return
		}
		var msg rpcMessage
		if json.Unmarshal(line, &msg) != nil {
			return
		}
		// Server-initiated request (has both id and method).
		if msg.Method != "" && len(msg.ID) > 0 && string(msg.ID) != "null" {
			i.handleServerRequest(msg)
			return
		}
		// Response to a client request (has id, no method).
		if msg.Method == "" && len(msg.ID) > 0 && string(msg.ID) != "null" {
			var id int64
			if json.Unmarshal(msg.ID, &id) == nil {
				i.mu.Lock()
				ch := i.pending[id]
				delete(i.pending, id)
				i.mu.Unlock()
				if ch != nil {
					// ch is buffered and removed from pending, so this is the only send.
					select {
					case ch <- rpcResponse{Result: msg.Result, Error: msg.Error}:
					default:
					}
				}
			}
			return
		}
		// Notification.
		if msg.Method != "" {
			i.handleNotification(msg)
		}
	}, func(n int) {
		i.appendOutput(fmt.Sprintf("[app-server] dropped oversized stdout line (%d bytes)\n", n))
	})
	// os.ErrClosed means waitLoop closed the pipe after its drain timeout.
	if err != nil && !errors.Is(err, os.ErrClosed) {
		i.appendOutput(fmt.Sprintf("[app-server] stdout read failed: %v\n", err))
	}
}

func (i *Instance) readStderr(r io.Reader) {
	_ = readLines(r, maxStderrLine, func(line []byte) {
		text := strings.TrimSpace(string(line))
		if text != "" {
			i.appendOutput("[stderr] " + text + "\n")
		}
	}, func(n int) {
		i.appendOutput(fmt.Sprintf("[app-server] dropped oversized stderr line (%d bytes)\n", n))
	})
}

// readLines calls fn for each newline-terminated line of r (without the
// newline) until EOF. Lines longer than max are discarded and reported to
// tooLong, so the pipe keeps draining instead of stalling the child.
func readLines(r io.Reader, max int, fn func([]byte), tooLong func(int)) error {
	br := bufio.NewReaderSize(r, 64<<10)
	var line []byte
	size, dropped := 0, false
	for {
		chunk, err := br.ReadSlice('\n')
		size += len(chunk)
		if !dropped {
			if size > max+1 {
				dropped, line = true, nil
			} else {
				line = append(line, chunk...)
			}
		}
		if errors.Is(err, bufio.ErrBufferFull) {
			continue
		}
		if size > 0 {
			if dropped {
				tooLong(size)
			} else {
				fn(bytes.TrimRight(line, "\r\n"))
			}
		}
		line, size, dropped = line[:0], 0, false
		if err != nil {
			if errors.Is(err, io.EOF) {
				return nil
			}
			return err
		}
	}
}

func (i *Instance) waitLoop() {
	err := i.cmd.Wait()
	// Let the read loops drain what the process wrote before exiting. A
	// grandchild may still hold the write ends, so the wait is bounded.
	readersDone := make(chan struct{})
	go func() {
		i.readers.Wait()
		close(readersDone)
	}()
	select {
	case <-readersDone:
	case <-time.After(outputDrainTimeout):
		for _, f := range i.outputs {
			_ = f.Close()
		}
		<-readersDone
	}
	for _, f := range i.outputs {
		_ = f.Close()
	}
	exitCode := 0
	if err != nil {
		var exitErr *exec.ExitError
		if errors.As(err, &exitErr) {
			exitCode = exitErr.ExitCode()
		} else {
			exitCode = 1
		}
	}

	intentional := i.intentional.Load()
	i.exited.Store(true)
	i.appendOutput(fmt.Sprintf("\n[app-server] exited (code=%d)\n", exitCode))

	alive := false
	i.broadcast(Event{
		Type:      "status",
		Activity:  "",
		Alive:     &alive,
		ThreadID:  i.ThreadID(),
		Timestamp: time.Now().UTC().Format(time.RFC3339),
	})

	i.mu.Lock()
	for id, ch := range i.pending {
		close(ch)
		delete(i.pending, id)
	}
	for ch := range i.subs {
		close(ch)
		delete(i.subs, ch)
	}
	lf := i.logFile
	i.logFile = nil
	i.mu.Unlock()

	if lf != nil {
		_ = lf.Close()
	}
	if i.transcripts != nil {
		if err := i.transcripts.EndSession(context.Background(), i.team, i.agent, i.runID); err != nil {
			slog.Warn("finalize run transcript", "team", i.team, "agent", i.agent, "err", err)
		}
	}

	i.mgr.mu.Lock()
	if i.mgr.instances[i.key] == i {
		delete(i.mgr.instances, i.key)
	}
	reportExit := i.started.Load()
	i.mgr.mu.Unlock()

	close(i.done)

	if i.onExit != nil && reportExit {
		i.onExit(exitCode, intentional)
	}
}

func (i *Instance) handleServerRequest(msg rpcMessage) {
	if i.skipPermissions {
		switch msg.Method {
		case "item/commandExecution/requestApproval", "item/fileChange/requestApproval":
			i.respondServerRequest(msg.ID, map[string]string{"decision": "accept"})
			return
		case "item/permissions/requestApproval":
			var p struct {
				Permissions json.RawMessage `json:"permissions"`
			}
			_ = json.Unmarshal(msg.Params, &p)
			if len(p.Permissions) == 0 {
				p.Permissions = json.RawMessage("{}")
			}
			i.respondServerRequest(msg.ID, map[string]any{"permissions": p.Permissions, "scope": "turn"})
			return
		}
	}
	i.setActivity(ActivityBlocked)
	i.appendOutput(fmt.Sprintf("\n[approval requested: %s] %s\n", msg.Method, truncateForLog(string(msg.Params), 600)))
}

func (i *Instance) handleNotification(msg rpcMessage) {
	switch msg.Method {
	case "thread/tokenUsage/updated":
		i.recordTurnUsage(msg.Params)
	case "turn/started":
		var p struct {
			Turn struct {
				ID string `json:"id"`
			} `json:"turn"`
		}
		if json.Unmarshal(msg.Params, &p) == nil {
			if p.Turn.ID != "" {
				i.recordMessage(transcript.Message{TurnID: p.Turn.ID, Role: "system", Kind: "turnStarted"})
			}
			i.setTurnStarted(p.Turn.ID)
		}
	case "turn/completed":
		var p struct {
			Turn struct {
				ID     string `json:"id"`
				Status string `json:"status"`
			} `json:"turn"`
		}
		if json.Unmarshal(msg.Params, &p) == nil {
			if p.Turn.ID != "" {
				i.recordMessage(transcript.Message{TurnID: p.Turn.ID, Role: "system", Kind: "turnCompleted", Content: p.Turn.Status})
			}
			i.setTurnCompleted(p.Turn.ID, p.Turn.Status)
		}
	case "item/agentMessage/delta":
		var p struct {
			TurnID string `json:"turnId"`
			ItemID string `json:"itemId"`
			Delta  string `json:"delta"`
		}
		if json.Unmarshal(msg.Params, &p) == nil && p.Delta != "" {
			i.appendItemDelta(p.ItemID, p.Delta)
			i.appendOutput(p.Delta)
			i.broadcast(Event{
				Type: "item_delta", Role: "assistant", Kind: "agentMessage",
				TurnID: p.TurnID, ItemID: p.ItemID, Data: p.Delta,
				Timestamp: time.Now().UTC().Format(time.RFC3339),
			})
		}
	case "item/reasoning/summaryTextDelta", "item/reasoning/textDelta", "item/plan/delta":
		var p struct {
			TurnID string `json:"turnId"`
			ItemID string `json:"itemId"`
			Delta  string `json:"delta"`
		}
		if json.Unmarshal(msg.Params, &p) == nil && p.Delta != "" {
			kind := "reasoning"
			if msg.Method == "item/plan/delta" {
				kind = "plan"
			}
			i.appendItemDelta(p.ItemID, p.Delta)
			i.broadcast(Event{
				Type: "item_delta", Role: "assistant", Kind: kind,
				TurnID: p.TurnID, ItemID: p.ItemID, Data: p.Delta,
				Timestamp: time.Now().UTC().Format(time.RFC3339),
			})
		}
	case "item/commandExecution/outputDelta", "item/fileChange/outputDelta":
		var p struct {
			TurnID string `json:"turnId"`
			ItemID string `json:"itemId"`
			Delta  string `json:"delta"`
		}
		if json.Unmarshal(msg.Params, &p) == nil && p.Delta != "" {
			kind := "commandExecution"
			if msg.Method == "item/fileChange/outputDelta" {
				kind = "fileChange"
			}
			i.appendItemDelta(p.ItemID, p.Delta)
			i.appendOutput(p.Delta)
			i.broadcast(Event{
				Type: "item_delta", Role: "tool", Kind: kind,
				TurnID: p.TurnID, ItemID: p.ItemID, Data: p.Delta,
				Timestamp: time.Now().UTC().Format(time.RFC3339),
			})
		}
	case "item/started":
		var p struct {
			TurnID string `json:"turnId"`
			Item   struct {
				ID      string `json:"id"`
				Type    string `json:"type"`
				Command string `json:"command"`
				Tool    string `json:"tool"`
				Server  string `json:"server"`
			} `json:"item"`
		}
		if json.Unmarshal(msg.Params, &p) == nil {
			if action := describeItemAction(p.Item.Type, p.Item.Command, p.Item.Tool); action != "" {
				i.setAction(action)
			}
			switch p.Item.Type {
			case "commandExecution", "mcpToolCall", "fileChange", "webSearch", "dynamicToolCall",
				"collabAgentToolCall", "functionCallOutput", "imageView", "imageGeneration", "subAgentActivity":
				i.recordMessage(transcript.Message{TurnID: p.TurnID, ItemID: p.Item.ID, Role: "system", Kind: "toolStarted"})
			}
			switch p.Item.Type {
			case "commandExecution":
				meta := map[string]any{"command": p.Item.Command}
				i.setItemMeta(p.Item.ID, meta)
				if p.Item.Command != "" {
					i.appendOutput(fmt.Sprintf("\n$ %s\n", p.Item.Command))
				}
				i.broadcast(Event{
					Type: "item_start", Role: "tool", Kind: "commandExecution",
					TurnID: p.TurnID, ItemID: p.Item.ID, Metadata: meta,
					Timestamp: time.Now().UTC().Format(time.RFC3339),
				})
			case "mcpToolCall":
				meta := map[string]any{"server": p.Item.Server, "tool": p.Item.Tool}
				i.setItemMeta(p.Item.ID, meta)
				i.appendOutput(fmt.Sprintf("\n[mcp] %s/%s\n", p.Item.Server, p.Item.Tool))
				i.broadcast(Event{
					Type: "item_start", Role: "tool", Kind: "mcpToolCall",
					TurnID: p.TurnID, ItemID: p.Item.ID, Metadata: meta,
					Timestamp: time.Now().UTC().Format(time.RFC3339),
				})
			case "fileChange":
				i.appendOutput("\n[fileChange]\n")
				i.broadcast(Event{
					Type: "item_start", Role: "tool", Kind: "fileChange",
					TurnID: p.TurnID, ItemID: p.Item.ID,
					Timestamp: time.Now().UTC().Format(time.RFC3339),
				})
			case "agentMessage":
				i.appendOutput("\n")
				i.broadcast(Event{
					Type: "item_start", Role: "assistant", Kind: "agentMessage",
					TurnID: p.TurnID, ItemID: p.Item.ID,
					Timestamp: time.Now().UTC().Format(time.RFC3339),
				})
			case "reasoning", "plan":
				i.broadcast(Event{
					Type: "item_start", Role: "assistant", Kind: p.Item.Type,
					TurnID: p.TurnID, ItemID: p.Item.ID,
					Timestamp: time.Now().UTC().Format(time.RFC3339),
				})
			case "webSearch":
				i.broadcast(Event{
					Type: "item_start", Role: "tool", Kind: "webSearch",
					TurnID: p.TurnID, ItemID: p.Item.ID,
					Timestamp: time.Now().UTC().Format(time.RFC3339),
				})
			case "dynamicToolCall", "collabAgentToolCall", "functionCallOutput", "imageView", "imageGeneration", "subAgentActivity":
				meta := map[string]any{}
				if p.Item.Tool != "" {
					meta["tool"] = p.Item.Tool
				}
				if p.Item.Server != "" {
					meta["server"] = p.Item.Server
				}
				i.setItemMeta(p.Item.ID, meta)
				i.broadcast(Event{
					Type: "item_start", Role: "tool", Kind: p.Item.Type,
					TurnID: p.TurnID, ItemID: p.Item.ID, Metadata: meta,
					Timestamp: time.Now().UTC().Format(time.RFC3339),
				})
			}
		}
	case "item/completed":
		var rawItem struct {
			ThreadID string          `json:"threadId"`
			TurnID   string          `json:"turnId"`
			Item     json.RawMessage `json:"item"`
		}
		var p struct {
			ThreadID string `json:"threadId"`
			TurnID   string `json:"turnId"`
			Item     struct {
				ID               string          `json:"id"`
				Type             string          `json:"type"`
				Text             string          `json:"text"`
				Summary          []string        `json:"summary"`
				Content          []string        `json:"content"`
				Command          string          `json:"command"`
				Query            string          `json:"query"`
				Path             string          `json:"path"`
				SavedPath        string          `json:"savedPath"`
				Review           string          `json:"review"`
				Name             string          `json:"name"`
				Server           string          `json:"server"`
				Tool             string          `json:"tool"`
				Output           json.RawMessage `json:"output"`
				Result           json.RawMessage `json:"result"`
				Error            json.RawMessage `json:"error"`
				AggregatedOutput string          `json:"aggregatedOutput"`
				ExitCode         *int            `json:"exitCode"`
				Changes          []struct {
					Path string `json:"path"`
					Diff string `json:"diff"`
				} `json:"changes"`
			} `json:"item"`
		}
		_ = json.Unmarshal(msg.Params, &rawItem)
		if json.Unmarshal(msg.Params, &p) == nil {
			buffered, meta := i.takeItemBuffer(p.Item.ID)
			switch p.Item.Type {
			case "agentMessage":
				i.appendOutput("\n")
				content := p.Item.Text
				if content == "" {
					content = buffered
				}
				i.broadcast(Event{
					Type: "item_done", Role: "assistant", Kind: "agentMessage",
					TurnID: p.TurnID, ItemID: p.Item.ID, Data: content,
					Timestamp: time.Now().UTC().Format(time.RFC3339),
				})
				if content != "" {
					i.recordMessage(transcript.Message{
						ThreadID: p.ThreadID, TurnID: p.TurnID, ItemID: p.Item.ID,
						Role: "assistant", Kind: "agentMessage", Content: content,
					})
				}
			case "commandExecution":
				if p.Item.ExitCode != nil && *p.Item.ExitCode != 0 {
					i.appendOutput(fmt.Sprintf("[exit %d]\n", *p.Item.ExitCode))
				}
				if meta == nil {
					meta = map[string]any{}
				}
				if p.Item.Command != "" {
					meta["command"] = p.Item.Command
				}
				if p.Item.ExitCode != nil {
					meta["exitCode"] = *p.Item.ExitCode
				}
				content := p.Item.AggregatedOutput
				if content == "" {
					content = buffered
				}
				i.broadcast(Event{
					Type: "item_done", Role: "tool", Kind: "commandExecution",
					TurnID: p.TurnID, ItemID: p.Item.ID, Data: content, Metadata: meta,
					Timestamp: time.Now().UTC().Format(time.RFC3339),
				})
				i.recordMessage(transcript.Message{
					ThreadID: p.ThreadID, TurnID: p.TurnID, ItemID: p.Item.ID,
					Role: "tool", Kind: "commandExecution", Content: content, Metadata: marshalMeta(meta),
				})
			case "fileChange":
				var paths []string
				var diffs []string
				for _, ch := range p.Item.Changes {
					if ch.Path != "" {
						paths = append(paths, ch.Path)
						i.appendOutput(fmt.Sprintf("  modified: %s\n", ch.Path))
						if ch.Diff != "" {
							diffs = append(diffs, ch.Path+"\n"+ch.Diff)
						}
					}
				}
				content := strings.Join(diffs, "\n")
				if content == "" {
					content = buffered
				}
				fcMeta := map[string]any{"paths": paths}
				i.broadcast(Event{
					Type: "item_done", Role: "tool", Kind: "fileChange",
					TurnID: p.TurnID, ItemID: p.Item.ID, Data: content, Metadata: fcMeta,
					Timestamp: time.Now().UTC().Format(time.RFC3339),
				})
				i.recordMessage(transcript.Message{
					ThreadID: p.ThreadID, TurnID: p.TurnID, ItemID: p.Item.ID,
					Role: "tool", Kind: "fileChange", Content: content,
					Metadata: marshalMeta(fcMeta),
				})
			case "reasoning":
				var parts []string
				for _, s := range p.Item.Summary {
					if t := strings.TrimSpace(s); t != "" {
						parts = append(parts, t)
					}
				}
				if len(parts) == 0 {
					for _, s := range p.Item.Content {
						if t := strings.TrimSpace(s); t != "" {
							parts = append(parts, t)
						}
					}
				}
				content := strings.Join(parts, "\n\n")
				if content == "" {
					content = strings.TrimSpace(buffered)
				}
				if content != "" {
					i.broadcast(Event{
						Type: "item_done", Role: "assistant", Kind: "reasoning",
						TurnID: p.TurnID, ItemID: p.Item.ID, Data: content,
						Timestamp: time.Now().UTC().Format(time.RFC3339),
					})
					i.recordMessage(transcript.Message{
						ThreadID: p.ThreadID, TurnID: p.TurnID, ItemID: p.Item.ID,
						Role: "assistant", Kind: "reasoning", Content: content,
					})
				}
			case "plan":
				content := strings.TrimSpace(p.Item.Text)
				if content == "" {
					content = strings.TrimSpace(buffered)
				}
				if content != "" {
					i.broadcast(Event{
						Type: "item_done", Role: "assistant", Kind: "plan",
						TurnID: p.TurnID, ItemID: p.Item.ID, Data: content,
						Timestamp: time.Now().UTC().Format(time.RFC3339),
					})
					i.recordMessage(transcript.Message{
						ThreadID: p.ThreadID, TurnID: p.TurnID, ItemID: p.Item.ID,
						Role: "assistant", Kind: "plan", Content: content,
					})
				}
			case "webSearch":
				wsMeta := map[string]any{"query": p.Item.Query}
				i.broadcast(Event{
					Type: "item_done", Role: "tool", Kind: "webSearch",
					TurnID: p.TurnID, ItemID: p.Item.ID, Data: p.Item.Query, Metadata: wsMeta,
					Timestamp: time.Now().UTC().Format(time.RFC3339),
				})
				i.recordMessage(transcript.Message{
					ThreadID: p.ThreadID, TurnID: p.TurnID, ItemID: p.Item.ID,
					Role: "tool", Kind: "webSearch", Content: p.Item.Query, Metadata: marshalMeta(wsMeta),
				})
			case "mcpToolCall":
				if meta == nil {
					meta = map[string]any{}
				}
				if p.Item.Server != "" {
					meta["server"] = p.Item.Server
				}
				if p.Item.Tool != "" {
					meta["tool"] = p.Item.Tool
				}
				content := buffered
				if content == "" && len(p.Item.Error) > 0 && string(p.Item.Error) != "null" {
					content = string(p.Item.Error)
				}
				if content == "" && len(p.Item.Result) > 0 && string(p.Item.Result) != "null" {
					content = string(p.Item.Result)
				}
				i.broadcast(Event{
					Type: "item_done", Role: "tool", Kind: "mcpToolCall",
					TurnID: p.TurnID, ItemID: p.Item.ID, Data: content, Metadata: meta,
					Timestamp: time.Now().UTC().Format(time.RFC3339),
				})
				i.recordMessage(transcript.Message{
					ThreadID: p.ThreadID, TurnID: p.TurnID, ItemID: p.Item.ID,
					Role: "tool", Kind: "mcpToolCall", Content: content, Metadata: marshalMeta(meta),
				})
			case "contextCompaction":
				i.broadcast(Event{
					Type: "item_done", Role: "system", Kind: "contextCompaction",
					TurnID: p.TurnID, ItemID: p.Item.ID, Data: "Context compacted",
					Timestamp: time.Now().UTC().Format(time.RFC3339),
				})
				i.recordMessage(transcript.Message{
					ThreadID: p.ThreadID, TurnID: p.TurnID, ItemID: p.Item.ID,
					Role: "system", Kind: "contextCompaction", Content: "Context compacted",
				})
			case "enteredReviewMode", "exitedReviewMode":
				text := strings.TrimSpace(p.Item.Review)
				if text == "" {
					text = p.Item.Type
				}
				i.broadcast(Event{
					Type: "item_done", Role: "system", Kind: p.Item.Type,
					TurnID: p.TurnID, ItemID: p.Item.ID, Data: text,
					Timestamp: time.Now().UTC().Format(time.RFC3339),
				})
				i.recordMessage(transcript.Message{
					ThreadID: p.ThreadID, TurnID: p.TurnID, ItemID: p.Item.ID,
					Role: "system", Kind: p.Item.Type, Content: text,
				})
			case "userMessage":
				// Already recorded by SendMessage (prompt/steer).
			default:
				if p.Item.Type == "" {
					break
				}
				if meta == nil {
					meta = map[string]any{}
				}
				if p.Item.Tool != "" {
					meta["tool"] = p.Item.Tool
				} else if p.Item.Name != "" {
					meta["tool"] = p.Item.Name
				}
				if p.Item.Path != "" {
					meta["path"] = p.Item.Path
				} else if p.Item.SavedPath != "" {
					meta["path"] = p.Item.SavedPath
				}
				content := buffered
				switch {
				case content != "":
				case p.Item.Text != "":
					content = p.Item.Text
				case len(p.Item.Output) > 0 && string(p.Item.Output) != "null":
					content = string(p.Item.Output)
				case len(p.Item.Result) > 0 && string(p.Item.Result) != "null":
					content = string(p.Item.Result)
				case len(p.Item.Error) > 0 && string(p.Item.Error) != "null":
					content = string(p.Item.Error)
				case p.Item.Path != "":
					content = p.Item.Path
				case len(rawItem.Item) > 0:
					content = string(rawItem.Item)
				}
				i.broadcast(Event{
					Type: "item_done", Role: "tool", Kind: p.Item.Type,
					TurnID: p.TurnID, ItemID: p.Item.ID, Data: content, Metadata: meta,
					Timestamp: time.Now().UTC().Format(time.RFC3339),
				})
				i.recordMessage(transcript.Message{
					ThreadID: p.ThreadID, TurnID: p.TurnID, ItemID: p.Item.ID,
					Role: "tool", Kind: p.Item.Type, Content: content, Metadata: marshalMeta(meta),
				})
			}
		}
	case "error":
		var p struct {
			ThreadID  string          `json:"threadId"`
			TurnID    string          `json:"turnId"`
			Error     json.RawMessage `json:"error"`
			WillRetry bool            `json:"willRetry"`
		}
		if json.Unmarshal(msg.Params, &p) == nil {
			i.appendOutput(fmt.Sprintf("\n[error willRetry=%v] %s\n", p.WillRetry, string(p.Error)))
			i.broadcast(Event{
				Type: "message", Role: "error", Kind: "error",
				TurnID: p.TurnID, Data: string(p.Error),
				Metadata:  map[string]any{"willRetry": p.WillRetry},
				Timestamp: time.Now().UTC().Format(time.RFC3339),
			})
			i.recordMessage(transcript.Message{
				ThreadID: p.ThreadID, TurnID: p.TurnID, Role: "error", Kind: "error",
				Content:  string(p.Error),
				Metadata: marshalMeta(map[string]any{"willRetry": p.WillRetry}),
			})
		}
	}
}

func (i *Instance) setTurnStarted(turnID string) {
	i.mu.Lock()
	if turnID != "" {
		if _, done := i.completedTurns[turnID]; done {
			i.mu.Unlock()
			return
		}
	}
	i.activeTurnID = turnID
	changed := i.activity != ActivityWorking
	i.activity = ActivityWorking
	threadID := i.threadID
	i.mu.Unlock()
	if changed {
		alive := true
		i.broadcast(Event{
			Type:      "status",
			Activity:  ActivityWorking,
			Alive:     &alive,
			ThreadID:  threadID,
			Timestamp: time.Now().UTC().Format(time.RFC3339),
		})
		if i.onActivity != nil {
			i.onActivity(ActivityWorking)
		}
	}
}

func (i *Instance) setTurnCompleted(turnID, status string) {
	i.mu.Lock()
	if turnID != "" {
		if i.completedTurns == nil || len(i.completedTurns) >= 64 {
			i.completedTurns = make(map[string]struct{}, 8)
		}
		i.completedTurns[turnID] = struct{}{}
	}
	if turnID == "" || i.activeTurnID == turnID {
		i.activeTurnID = ""
		// Items of an interrupted turn never complete; drop their buffers.
		clear(i.itemText)
		clear(i.itemMeta)
	}
	changed := i.activity != ActivityWaiting || i.action != ""
	i.activity = ActivityWaiting
	i.action = ""
	threadID := i.threadID
	applyPending := i.activeTurnID == "" && i.hasPendingInst && threadID != ""
	i.mu.Unlock()
	if status != "" && status != "completed" {
		i.appendOutput(fmt.Sprintf("\n[turn %s]\n", status))
	}
	if applyPending {
		go func() {
			ctx, cancel := context.WithTimeout(context.Background(), rpcTimeout)
			defer cancel()
			if err := i.applyInstructions(ctx); err != nil {
				i.appendOutput(fmt.Sprintf("[app-server] %v\n", err))
			}
		}()
	}
	if changed {
		alive := true
		i.broadcast(Event{
			Type:      "status",
			Activity:  ActivityWaiting,
			Alive:     &alive,
			ThreadID:  threadID,
			Timestamp: time.Now().UTC().Format(time.RFC3339),
		})
		if i.onActivity != nil {
			i.onActivity(ActivityWaiting)
		}
	}
}

func (i *Instance) appendItemDelta(itemID, delta string) {
	if itemID == "" || delta == "" {
		return
	}
	i.mu.Lock()
	sb := i.itemText[itemID]
	if sb == nil {
		sb = &strings.Builder{}
		i.itemText[itemID] = sb
	}
	sb.WriteString(delta)
	i.mu.Unlock()
}

func (i *Instance) setItemMeta(itemID string, meta map[string]any) {
	if itemID == "" {
		return
	}
	// Store a copy: the caller broadcasts meta to subscribers, and
	// item/completed later writes into the stored map.
	i.mu.Lock()
	i.itemMeta[itemID] = maps.Clone(meta)
	i.mu.Unlock()
}

func (i *Instance) takeItemBuffer(itemID string) (string, map[string]any) {
	if itemID == "" {
		return "", nil
	}
	i.mu.Lock()
	defer i.mu.Unlock()
	var text string
	if sb := i.itemText[itemID]; sb != nil {
		text = sb.String()
		delete(i.itemText, itemID)
	}
	meta := i.itemMeta[itemID]
	delete(i.itemMeta, itemID)
	return text, meta
}

func (i *Instance) recordMessage(msg transcript.Message) {
	if i.transcripts == nil {
		return
	}
	msg.Team = i.team
	msg.Agent = i.agent
	msg.RunID = i.runID
	if msg.ThreadID == "" {
		msg.ThreadID = i.ThreadID()
	}
	_ = i.transcripts.AppendMessage(context.Background(), msg)
}

func marshalMeta(m map[string]any) string {
	if len(m) == 0 {
		return "{}"
	}
	raw, err := json.Marshal(m)
	if err != nil {
		return "{}"
	}
	return string(raw)
}

func describeItemAction(itemType, command, tool string) string {
	switch itemType {
	case "commandExecution":
		cmd := strings.Join(strings.Fields(command), " ")
		if cmd == "" {
			return "running command"
		}
		return "running: " + truncateForLog(cmd, 48)
	case "mcpToolCall":
		if tool != "" {
			return "tool: " + truncateForLog(tool, 40)
		}
		return "tool call"
	case "fileChange":
		return "editing files"
	case "agentMessage":
		return "replying"
	case "reasoning":
		return "thinking"
	case "plan":
		return "planning"
	case "webSearch":
		return "web search"
	case "dynamicToolCall", "collabAgentToolCall", "subAgentActivity":
		if tool != "" {
			return "tool: " + truncateForLog(tool, 40)
		}
		return itemType
	default:
		return ""
	}
}

func (i *Instance) setAction(action string) {
	i.mu.Lock()
	if i.action == action {
		i.mu.Unlock()
		return
	}
	i.action = action
	activity := i.activity
	threadID := i.threadID
	i.mu.Unlock()
	alive := !i.exited.Load()
	i.broadcast(Event{
		Type:      "status",
		Activity:  activity,
		Action:    action,
		Alive:     &alive,
		ThreadID:  threadID,
		Timestamp: time.Now().UTC().Format(time.RFC3339),
	})
}

func (i *Instance) setActivity(activity string) {
	i.mu.Lock()
	changed := i.activity != activity
	i.activity = activity
	action := i.action
	threadID := i.threadID
	i.mu.Unlock()
	if changed {
		alive := true
		i.broadcast(Event{
			Type:      "status",
			Activity:  activity,
			Action:    action,
			Alive:     &alive,
			ThreadID:  threadID,
			Timestamp: time.Now().UTC().Format(time.RFC3339),
		})
		if i.onActivity != nil {
			i.onActivity(activity)
		}
	}
}

func (i *Instance) appendOutput(text string) {
	if text == "" {
		return
	}
	i.mu.Lock()
	i.buf = append(i.buf, text...)
	if len(i.buf) > maxBufferBytes {
		cut := len(i.buf) - maxBufferBytes
		// Start the kept tail on a whole character.
		for cut < len(i.buf) && !utf8.RuneStart(i.buf[cut]) {
			cut++
		}
		i.buf = append([]byte(nil), i.buf[cut:]...)
	}
	if i.logFile != nil {
		_, _ = i.logFile.WriteString(text)
	}
	i.mu.Unlock()
	i.broadcast(Event{
		Type:      "output",
		Data:      text,
		Timestamp: time.Now().UTC().Format(time.RFC3339),
	})
}

func (i *Instance) broadcast(ev Event) {
	i.mu.Lock()
	for ch := range i.subs {
		select {
		case ch <- ev:
		default:
			// Drop for slow consumers rather than blocking the read loop.
		}
	}
	i.mu.Unlock()
}

func truncateForLog(s string, max int) string {
	if len(s) <= max {
		return s
	}
	// Cut on a character boundary so multi-byte text stays valid UTF-8.
	for max > 0 && !utf8.RuneStart(s[max]) {
		max--
	}
	return s[:max] + "..."
}
