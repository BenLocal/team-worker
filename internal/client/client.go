// Package client talks to team-workerd over a Unix socket or authenticated HTTP.
package client

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"time"

	"github.com/benlocal/team-worker/internal/config"
	"github.com/benlocal/team-worker/internal/sysproc"
)

// APIError is an error reported by the daemon.
type APIError struct {
	Status int
	Msg    string
}

func (e *APIError) Error() string { return e.Msg }

// IsConflict reports a lock or duplicate conflict from the daemon.
func IsConflict(err error) bool {
	var e *APIError
	return errors.As(err, &e) && e.Status == http.StatusConflict
}

// IsUnavailable reports that the daemon is stopping or not reachable, which
// long-running watchers treat as a reason to retry.
func IsUnavailable(err error) bool {
	var e *APIError
	if errors.As(err, &e) {
		return e.Status == http.StatusServiceUnavailable
	}
	return isUnreachable(err) || errors.Is(err, io.EOF) || errors.Is(err, io.ErrUnexpectedEOF)
}

type Client struct {
	base    string
	http    *http.Client
	apiKey  string
	remote  bool
	initErr error
	// start launches the daemon when the socket is not answering; nil disables it.
	start func(context.Context) error
}

// New returns a client for the daemon serving dataDir. Unless
// TEAM_WORKER_NO_AUTOSTART is set, it starts team-workerd on first use.
func New(dataDir string) *Client {
	if address := config.ServerURL(); address != "" {
		c, err := NewRemote(address, config.APIKey())
		if err != nil {
			return &Client{initErr: err}
		}
		return c
	}
	socket := config.SocketPath(dataDir)
	c := &Client{
		base: "http://team-workerd",
		http: &http.Client{Transport: &http.Transport{
			DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
				var d net.Dialer
				return d.DialContext(ctx, "unix", socket)
			},
		}},
	}
	if os.Getenv("TEAM_WORKER_NO_AUTOSTART") == "" {
		c.start = func(ctx context.Context) error { return startDaemon(ctx, c, dataDir) }
	}
	return c
}

// Remote reports whether the client reaches the daemon over HTTP from
// another machine rather than through the local socket.
func (c *Client) Remote() bool { return c.remote }

// NewHTTP returns a client for an arbitrary base URL; tests use it with httptest.
func NewHTTP(base string, hc *http.Client) *Client { return &Client{base: base, http: hc} }

// NewRemote uses a fixed remote endpoint and never starts a local daemon.
func NewRemote(base, apiKey string) (*Client, error) {
	u, err := url.Parse(base)
	if err != nil || u == nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" || u.User != nil || u.RawQuery != "" || u.Fragment != "" {
		return nil, fmt.Errorf("remote server URL must be an http(s) URL without credentials, query or fragment")
	}
	transport := http.DefaultTransport.(*http.Transport).Clone()
	transport.ResponseHeaderTimeout = 70 * time.Second
	return &Client{base: strings.TrimRight(base, "/"), apiKey: apiKey, remote: true, http: &http.Client{
		Transport: transport, Timeout: 70 * time.Second,
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}}, nil
}

func (c *Client) do(ctx context.Context, method, path string, query url.Values, body, out any) error {
	err := c.doOnce(ctx, method, path, query, body, out)
	if err != nil && c.start != nil && isUnreachable(err) {
		if startErr := c.start(ctx); startErr != nil {
			return startErr
		}
		err = c.doOnce(ctx, method, path, query, body, out)
	}
	return err
}

func (c *Client) doOnce(ctx context.Context, method, path string, query url.Values, body, out any) error {
	if c.initErr != nil {
		return c.initErr
	}
	u := c.base + path
	if len(query) > 0 {
		u += "?" + query.Encode()
	}
	var reader io.Reader
	if body != nil {
		data, err := json.Marshal(body)
		if err != nil {
			return err
		}
		reader = bytes.NewReader(data)
	}
	req, err := http.NewRequestWithContext(ctx, method, u, reader)
	if err != nil {
		return err
	}
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	if c.apiKey != "" {
		req.Header.Set("Authorization", "Bearer "+c.apiKey)
	}
	resp, err := c.http.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	data, err := io.ReadAll(resp.Body)
	if err != nil {
		return err
	}
	if resp.StatusCode >= 300 {
		var e struct {
			Error string `json:"error"`
		}
		if json.Unmarshal(data, &e) != nil || e.Error == "" {
			e.Error = fmt.Sprintf("team-workerd returned %s", resp.Status)
			if resp.StatusCode == http.StatusNotFound && path != "/v1/health" {
				e.Error += "; check the API base path and CLI/daemon compatibility with config health"
			}
		}
		return &APIError{Status: resp.StatusCode, Msg: e.Error}
	}
	if out == nil {
		return nil
	}
	return json.Unmarshal(data, out)
}

func isUnreachable(err error) bool {
	return errors.Is(err, syscall.ENOENT) || errors.Is(err, syscall.ECONNREFUSED)
}

// startDaemon launches team-workerd detached from the CLI and waits for it
// to answer health checks. The binary is looked up next to the CLI first.
func startDaemon(ctx context.Context, c *Client, dataDir string) error {
	bin := "team-workerd"
	if exe, err := os.Executable(); err == nil {
		if p := filepath.Join(filepath.Dir(exe), "team-workerd"); fileExists(p) {
			bin = p
		}
	}
	path, err := exec.LookPath(bin)
	if err != nil {
		return fmt.Errorf("team-workerd is not running and was not found in PATH: %w", err)
	}
	if err := os.MkdirAll(dataDir, 0o700); err != nil {
		return err
	}
	out, err := os.OpenFile(config.OutPath(dataDir), os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o600)
	if err != nil {
		return err
	}
	defer out.Close()
	args := []string{"--data-dir", dataDir}
	// An explicit TEAM_WORKER_LOG_FILE wins; the daemon reads it itself.
	if os.Getenv("TEAM_WORKER_LOG_FILE") == "" {
		args = append(args, "--log-file", config.LogPath(dataDir))
	}
	cmd := exec.Command(path, args...)
	cmd.Stdout, cmd.Stderr = out, out
	cmd.SysProcAttr = sysproc.Detached()
	if err := cmd.Start(); err != nil {
		return fmt.Errorf("start team-workerd: %w", err)
	}
	go cmd.Wait()

	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		if c.Health(ctx) == nil {
			return nil
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(50 * time.Millisecond):
		}
	}
	return fmt.Errorf("team-workerd did not become ready; see %s and %s",
		config.LogPath(dataDir), config.OutPath(dataDir))
}

func fileExists(p string) bool {
	st, err := os.Stat(p)
	return err == nil && !st.IsDir()
}

func teamPath(team string, parts ...string) string {
	p := "/v1/teams/" + url.PathEscape(team)
	for _, part := range parts {
		p += "/" + url.PathEscape(part)
	}
	return p
}

func doJSON[T any](c *Client, ctx context.Context, method, path string, query url.Values, body any) (T, error) {
	var out T
	return out, c.do(ctx, method, path, query, body, &out)
}

func nonEmptyQuery(kv ...string) url.Values {
	q := url.Values{}
	for i := 0; i+1 < len(kv); i += 2 {
		if kv[i+1] != "" {
			q.Set(kv[i], kv[i+1])
		}
	}
	if len(q) == 0 {
		return nil
	}
	return q
}

// Health checks the daemon without auto-starting it.
func (c *Client) Health(ctx context.Context) error {
	return c.doOnce(ctx, http.MethodGet, "/v1/health", nil, nil, nil)
}

// IsNotFound reports a missing team, task or agent.
func IsNotFound(err error) bool {
	var e *APIError
	return errors.As(err, &e) && e.Status == http.StatusNotFound
}
