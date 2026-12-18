// Package apiclient is the Go client of the anvil serve contract: calls,
// the event stream, and finding a listening instance.
package apiclient

import (
	"bufio"
	"bytes"
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"

	"github.com/Broderick-Westrope/anvil/internal/api"
	"github.com/Broderick-Westrope/anvil/internal/hosts"
	"github.com/Broderick-Westrope/anvil/internal/workspace/apiconv"
	"github.com/Broderick-Westrope/anvil/internal/workspace/apiserver"
)

// maxEvent bounds one event's size; tool results can carry base64 media.
const maxEvent = 16 << 20

// Client talks to one listening instance.
type Client struct {
	http      *http.Client
	transport *http.Transport
	// ID identifies this client to the server, for holds, presence and
	// idempotency.
	ID string

	mu     sync.Mutex
	socket string
}

// New returns a client for the instance listening on socket.
func New(socket, clientID string) *Client {
	c := &Client{ID: clientID, socket: socket}
	c.transport = &http.Transport{
		DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
			c.mu.Lock()
			socket := c.socket
			c.mu.Unlock()
			return (&net.Dialer{}).DialContext(ctx, "unix", socket)
		},
		MaxIdleConnsPerHost: 8,
	}
	c.http = &http.Client{Transport: c.transport}
	return c
}

// SetSocket points the client at socket, as when its host restarted
// somewhere new. Requests already sent finish on the old socket.
func (c *Client) SetSocket(socket string) {
	c.mu.Lock()
	changed := c.socket != socket
	c.socket = socket
	c.mu.Unlock()
	if changed {
		c.transport.CloseIdleConnections()
	}
}

// NewID returns a random client ID with a readable prefix.
func NewID(prefix string) string {
	var b [6]byte
	_, _ = rand.Read(b[:])
	return prefix + "-" + hex.EncodeToString(b[:])
}

const base = "http://anvil"

// Info returns the instance's identity.
func (c *Client) Info(ctx context.Context) (api.Info, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, base+"/v1/info", nil)
	if err != nil {
		return api.Info{}, err
	}
	resp, err := c.http.Do(req)
	if err != nil {
		return api.Info{}, err
	}
	defer resp.Body.Close()
	var info api.Info
	if err := json.NewDecoder(resp.Body).Decode(&info); err != nil {
		return api.Info{}, fmt.Errorf("decode info: %w", err)
	}
	return info, nil
}

// Call invokes method with params and decodes its result into result,
// which may be nil. It returns the cursor after the call's effects. Every
// call carries a fresh idempotency key, and one retried after the
// connection dropped mid-request reuses it, so the server runs it once.
// Errors carrying a reason match the in-process workspace's sentinels.
func (c *Client) Call(ctx context.Context, method string, params, result any) (string, error) {
	body, err := json.Marshal(params)
	if err != nil {
		return "", fmt.Errorf("encode %s params: %w", method, err)
	}
	key := NewID("k")
	var resp api.CallResponse
	for attempt := range 2 {
		resp, err = c.do(ctx, method, key, body)
		if err == nil || attempt == 1 || !retriable(err) || ctx.Err() != nil {
			break
		}
	}
	if err != nil {
		return "", fmt.Errorf("call %s: %w", method, err)
	}
	if resp.Error != nil {
		return resp.Seq, apiconv.FromError(resp.Error)
	}
	if result != nil && len(resp.Result) > 0 {
		if err := json.Unmarshal(resp.Result, result); err != nil {
			return resp.Seq, fmt.Errorf("decode %s result: %w", method, err)
		}
	}
	return resp.Seq, nil
}

func (c *Client) do(ctx context.Context, method, key string, body []byte) (api.CallResponse, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, base+"/v1/call/"+url.PathEscape(method), bytes.NewReader(body))
	if err != nil {
		return api.CallResponse{}, err
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set(api.HeaderClient, c.ID)
	req.Header.Set(api.HeaderIdempotencyKey, key)
	resp, err := c.http.Do(req)
	if err != nil {
		return api.CallResponse{}, err
	}
	defer resp.Body.Close()
	var out api.CallResponse
	if err := json.NewDecoder(resp.Body).Decode(&out); err != nil {
		return api.CallResponse{}, fmt.Errorf("decode response (status %d): %w", resp.StatusCode, err)
	}
	return out, nil
}

func retriable(err error) bool {
	var netErr net.Error
	return errors.Is(err, io.EOF) || errors.Is(err, io.ErrUnexpectedEOF) || errors.As(err, &netErr)
}

// Events opens the event stream for scopes, resuming after since when it
// is non-empty, and calls fn with each event until ctx ends, the stream
// ends, or fn returns an error.
func (c *Client) Events(ctx context.Context, scopes []string, since string, fn func(api.Event) error) error {
	q := url.Values{}
	q.Set(api.QueryClient, c.ID)
	q.Set(api.QueryScopes, strings.Join(scopes, ","))
	if since != "" {
		q.Set(api.QuerySince, since)
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, base+"/v1/events?"+q.Encode(), nil)
	if err != nil {
		return err
	}
	req.Header.Set(api.HeaderClient, c.ID)
	resp, err := c.http.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("event stream: status %d", resp.StatusCode)
	}
	scanner := bufio.NewScanner(resp.Body)
	scanner.Buffer(make([]byte, 0, 64<<10), maxEvent)
	var data []byte
	for scanner.Scan() {
		line := scanner.Bytes()
		switch {
		case len(line) == 0:
			if len(data) == 0 {
				continue
			}
			var ev api.Event
			if err := json.Unmarshal(data, &ev); err != nil {
				return fmt.Errorf("decode event: %w", err)
			}
			data = data[:0]
			if err := fn(ev); err != nil {
				return err
			}
		case bytes.HasPrefix(line, []byte("data: ")):
			data = append(data, line[len("data: "):]...)
		}
	}
	if err := scanner.Err(); err != nil && ctx.Err() == nil {
		return fmt.Errorf("read event stream: %w", err)
	}
	return ctx.Err()
}

// Discover finds the listening instance to talk to: the one with process
// pid when pid isn't 0, or else, in order of preference, the host or
// window the caller runs under (an agent's shell), the plain host of the
// caller's own executable whose directory most deeply contains cwd, the
// chief host, and the window whose directory most deeply contains cwd. It
// fails when nothing matches, or when the first preference that matches
// matches more than one, rather than guess.
func Discover(dataDir string, pid int, cwd string) (api.Endpoint, error) {
	endpoints, err := liveEndpoints(dataDir)
	if err != nil {
		return api.Endpoint{}, err
	}
	if pid != 0 {
		for _, ep := range endpoints {
			if ep.PID == pid {
				return ep, nil
			}
		}
		return api.Endpoint{}, fmt.Errorf("no listening Anvil instance with pid %d", pid)
	}
	if resolved, err := filepath.EvalSymlinks(cwd); err == nil {
		cwd = resolved
	}
	c := chooser{cwd: cwd, ancestors: apiserver.Ancestors(os.Getpid())}
	if exe, err := os.Executable(); err == nil {
		c.executable = exe
		if resolved, err := filepath.EvalSymlinks(exe); err == nil {
			c.executable = resolved
		}
	}
	for _, prefer := range []func([]api.Endpoint) []api.Endpoint{c.underCaller, c.plainHosts, c.chiefHosts, c.windows} {
		best := prefer(endpoints)
		switch len(best) {
		case 0:
			continue
		case 1:
			return best[0], nil
		}
		var pids []string
		for _, ep := range best {
			pids = append(pids, strconv.Itoa(ep.PID))
		}
		return api.Endpoint{}, fmt.Errorf("several listening instances contain %s (pids %s); pass --pid", cwd, strings.Join(pids, ", "))
	}
	return api.Endpoint{}, fmt.Errorf("no listening Anvil instance contains %s; pass --pid", cwd)
}

// chooser ranks listening instances for a caller in cwd.
type chooser struct {
	cwd        string
	executable string
	ancestors  []int
}

// underCaller is the instance nearest the caller among its ancestors.
func (c chooser) underCaller(endpoints []api.Endpoint) []api.Endpoint {
	for _, pid := range c.ancestors {
		for _, ep := range endpoints {
			if ep.PID == pid {
				return []api.Endpoint{ep}
			}
		}
	}
	return nil
}

func (c chooser) plainHosts(endpoints []api.Endpoint) []api.Endpoint {
	return c.deepest(endpoints, func(ep api.Endpoint) bool {
		return ep.Key != "" && !isChief(ep) && ep.Executable == c.executable
	})
}

func (c chooser) chiefHosts(endpoints []api.Endpoint) []api.Endpoint {
	var out []api.Endpoint
	for _, ep := range endpoints {
		if ep.Key != "" && isChief(ep) {
			out = append(out, ep)
		}
	}
	return out
}

func (c chooser) windows(endpoints []api.Endpoint) []api.Endpoint {
	return c.deepest(endpoints, func(ep api.Endpoint) bool { return ep.Key == "" })
}

// deepest returns the endpoints keep accepts whose working directory is
// the deepest that contains cwd.
func (c chooser) deepest(endpoints []api.Endpoint, keep func(api.Endpoint) bool) []api.Endpoint {
	var best []api.Endpoint
	bestDepth := -1
	for _, ep := range endpoints {
		if !keep(ep) {
			continue
		}
		root := ep.WorkingDir
		if resolved, err := filepath.EvalSymlinks(root); err == nil {
			root = resolved
		}
		rel, err := filepath.Rel(root, c.cwd)
		if err != nil || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
			continue
		}
		depth := strings.Count(filepath.Clean(root), string(filepath.Separator))
		switch {
		case depth > bestDepth:
			best, bestDepth = []api.Endpoint{ep}, depth
		case depth == bestDepth:
			best = append(best, ep)
		}
	}
	return best
}

func isChief(ep api.Endpoint) bool {
	return ep.Key == hosts.ChiefKey || len(ep.ChiefSessionIDs) > 0
}

// liveEndpoints returns the endpoints of the listening instances still
// alive: hosts holding their lock (hosts.List), then the windows older
// binaries started with --listen whose process still runs.
func liveEndpoints(dataDir string) ([]api.Endpoint, error) {
	dir := filepath.Join(dataDir, "run")
	entries, err := os.ReadDir(dir)
	if err != nil {
		return nil, fmt.Errorf("no Anvil host runs (%s): %w", dir, err)
	}
	out, err := hosts.List(dir)
	if err != nil {
		return nil, err
	}
	return append(out, olderWindows(dir, entries)...), nil
}

// olderWindows reads the run files among entries with no host key, which
// only windows of binaries from before hosts write, keeping those whose
// process still runs.
func olderWindows(dir string, entries []os.DirEntry) []api.Endpoint {
	var out []api.Endpoint
	for _, e := range entries {
		name, ok := strings.CutSuffix(e.Name(), ".json")
		if !ok {
			continue
		}
		raw, err := os.ReadFile(filepath.Join(dir, name+".json"))
		if err != nil {
			continue
		}
		var ep api.Endpoint
		if json.Unmarshal(raw, &ep) != nil || ep.Key != "" {
			continue
		}
		if alive(ep.PID) {
			out = append(out, ep)
		}
	}
	return out
}
