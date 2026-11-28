package agents

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"sync"
	"time"
)

// DefaultCatalogTimeout bounds one provider's catalog read.
const DefaultCatalogTimeout = 20 * time.Second

// ModelOption is one model from a CLI's catalog. Account or auth metadata is
// never copied.
type ModelOption struct {
	ID      string `json:"id"`
	Name    string `json:"name,omitempty"`
	Default bool   `json:"default,omitempty"`
}

// ModelCatalog is a provider's live catalog plus the program that produced it.
type ModelCatalog struct {
	Provider string        `json:"provider"`
	Command  string        `json:"command"`
	Models   []ModelOption `json:"models"`
}

// Catalogs reads and caches model catalogs for the lifetime of one command.
// A failed read is cached too, so resolving several pools does not respawn a
// broken CLI; it is never replaced by a guessed default list.
type Catalogs struct {
	Detector Detector
	Timeout  time.Duration
	// Fetch returns the raw catalog payload; nil uses the real CLI protocol.
	Fetch func(ctx context.Context, provider, command string) (json.RawMessage, error)

	mu    sync.Mutex
	cache map[string]*catalogEntry
}

type catalogEntry struct {
	once    sync.Once
	catalog ModelCatalog
	err     error
}

// Models returns the provider's real model catalog.
func (c *Catalogs) Models(ctx context.Context, provider string) (ModelCatalog, error) {
	provider, err := CanonicalProvider(provider)
	if err != nil {
		return ModelCatalog{}, err
	}
	c.mu.Lock()
	if c.cache == nil {
		c.cache = map[string]*catalogEntry{}
	}
	entry := c.cache[provider]
	if entry == nil {
		entry = &catalogEntry{}
		c.cache[provider] = entry
	}
	c.mu.Unlock()
	entry.once.Do(func() { entry.catalog, entry.err = c.load(ctx, provider) })
	return entry.catalog, entry.err
}

func (c *Catalogs) load(ctx context.Context, provider string) (ModelCatalog, error) {
	timeout := c.Timeout
	if timeout <= 0 {
		timeout = DefaultCatalogTimeout
	}
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	installed := c.Detector.Detect(ctx, provider)
	if installed.Command == "" {
		return ModelCatalog{Provider: provider}, fmt.Errorf("%s", installed.Error)
	}
	fetch := c.Fetch
	if fetch == nil {
		fetch = fetchCatalog
	}
	raw, err := fetch(ctx, provider, installed.Command)
	if err != nil {
		if ctx.Err() != nil {
			err = fmt.Errorf("timed out after %s: %w", timeout, err)
		}
		return ModelCatalog{Provider: provider, Command: installed.Command}, fmt.Errorf("read %s model catalog: %w", provider, err)
	}
	models, err := ParseModels(provider, raw)
	return ModelCatalog{Provider: provider, Command: installed.Command, Models: models}, err
}

// fetchCatalog speaks each CLI's metadata protocol: codex answers app-server
// "model/list"; Claude Code answers the SDK initialize control
// request. Neither starts a model turn.
func fetchCatalog(ctx context.Context, provider, command string) (json.RawMessage, error) {
	if provider == "claude" {
		return claudeMetadata(ctx, command)
	}
	return appServerMetadata(ctx, command, "model/list", map[string]any{"includeHidden": false, "limit": 100})
}

// metadataProcess runs a short-lived metadata exchange; cancelling only
// affects this child process.
func metadataProcess(ctx context.Context, command string, args []string, exchange func(*json.Encoder, *bufio.Scanner) (json.RawMessage, error)) (json.RawMessage, error) {
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	cmd := exec.CommandContext(ctx, command, args...)
	cmd.WaitDelay = 2 * time.Second
	cmd.Dir = os.TempDir()
	in, err := cmd.StdinPipe()
	if err != nil {
		return nil, err
	}
	out, err := cmd.StdoutPipe()
	if err != nil {
		return nil, err
	}
	if err := cmd.Start(); err != nil {
		return nil, fmt.Errorf("start %s: %w", command, err)
	}
	defer func() { cancel(); _ = cmd.Wait() }()
	scanner := bufio.NewScanner(out)
	scanner.Buffer(make([]byte, 4096), 8*1024*1024)
	// The exchange runs in its own goroutine so a CLI whose children keep
	// stdout open cannot outlive the deadline; Wait's WaitDelay then closes
	// the pipes and unblocks it.
	type result struct {
		raw json.RawMessage
		err error
	}
	done := make(chan result, 1)
	go func() {
		raw, err := exchange(json.NewEncoder(in), scanner)
		done <- result{raw, err}
	}()
	select {
	case r := <-done:
		_ = in.Close()
		return r.raw, r.err
	case <-ctx.Done():
		return nil, ctx.Err()
	}
}

func appServerMetadata(ctx context.Context, command, method string, params any) (json.RawMessage, error) {
	args := []string{"app-server", "--listen", "stdio://"}
	return metadataProcess(ctx, command, args, func(enc *json.Encoder, sc *bufio.Scanner) (json.RawMessage, error) {
		init := map[string]any{"id": 1, "method": "initialize", "params": map[string]any{"clientInfo": map[string]string{"name": "gh-assistant", "version": "phase1"}}}
		if err := enc.Encode(init); err != nil {
			return nil, err
		}
		if _, err := readRPC(sc, 1); err != nil {
			return nil, err
		}
		if err := enc.Encode(map[string]string{"method": "initialized"}); err != nil {
			return nil, err
		}
		if err := enc.Encode(map[string]any{"id": 2, "method": method, "params": params}); err != nil {
			return nil, err
		}
		return readRPC(sc, 2)
	})
}

// readRPC skips notifications but keeps protocol errors; a closed stream is
// an error, never an empty result.
func readRPC(sc *bufio.Scanner, id int) (json.RawMessage, error) {
	for sc.Scan() {
		var msg struct {
			ID     *int            `json:"id"`
			Result json.RawMessage `json:"result"`
			Error  *struct {
				Message string `json:"message"`
			} `json:"error"`
		}
		if err := json.Unmarshal(sc.Bytes(), &msg); err != nil {
			return nil, fmt.Errorf("parse app-server message: %w", err)
		}
		if msg.ID == nil || *msg.ID != id {
			continue
		}
		if msg.Error != nil {
			return nil, fmt.Errorf("app-server: %s", msg.Error.Message)
		}
		return msg.Result, nil
	}
	if err := sc.Err(); err != nil {
		return nil, err
	}
	return nil, fmt.Errorf("app-server closed before responding")
}

// claudeArgs starts Claude Code with customizations, hooks, MCP servers,
// tools and session persistence off; only the control channel is used.
func claudeArgs() []string {
	return []string{
		"--print", "--safe-mode", "--no-session-persistence",
		"--strict-mcp-config", "--mcp-config", `{"mcpServers":{}}`,
		"--settings", `{"disableAllHooks":true}`, "--tools", "",
		"--input-format", "stream-json", "--output-format", "stream-json", "--verbose",
	}
}

const claudeRequestID = "gh-assistant-models"

func claudeMetadata(ctx context.Context, command string) (json.RawMessage, error) {
	return metadataProcess(ctx, command, claudeArgs(), func(enc *json.Encoder, sc *bufio.Scanner) (json.RawMessage, error) {
		req := map[string]any{"type": "control_request", "request_id": claudeRequestID, "request": map[string]any{"subtype": "initialize", "hooks": map[string]any{}}}
		if err := enc.Encode(req); err != nil {
			return nil, err
		}
		for sc.Scan() {
			var event struct {
				Type     string `json:"type"`
				Response struct {
					RequestID string          `json:"request_id"`
					Subtype   string          `json:"subtype"`
					Response  json.RawMessage `json:"response"`
				} `json:"response"`
			}
			if err := json.Unmarshal(sc.Bytes(), &event); err != nil {
				return nil, fmt.Errorf("parse claude control message: %w", err)
			}
			if event.Type == "control_response" && event.Response.RequestID == claudeRequestID {
				if event.Response.Subtype != "success" {
					return nil, fmt.Errorf("claude refused the initialize request")
				}
				return event.Response.Response, nil
			}
		}
		if err := sc.Err(); err != nil {
			return nil, err
		}
		return nil, fmt.Errorf("claude closed before the control response")
	})
}

// ParseModels validates a complete catalog. Unfinished pagination, empty
// results, invalid or duplicate IDs are errors, not a usable list.
func ParseModels(provider string, raw json.RawMessage) ([]ModelOption, error) {
	var envelope struct {
		Data []struct {
			ID      string `json:"id"`
			Name    string `json:"displayName"`
			Default bool   `json:"isDefault"`
			Hidden  bool   `json:"hidden"`
		} `json:"data"`
		Next   *string `json:"nextCursor"`
		Models []struct {
			ID   string `json:"value"`
			Name string `json:"displayName"`
		} `json:"models"`
	}
	if err := json.Unmarshal(raw, &envelope); err != nil {
		return nil, fmt.Errorf("invalid model catalog: %w", err)
	}
	if envelope.Next != nil && *envelope.Next != "" {
		return nil, fmt.Errorf("model catalog is paginated beyond one page; refusing a partial list")
	}
	var options []ModelOption
	seen := map[string]bool{}
	add := func(id, name string, def bool) error {
		if !ValidModelID(id) || seen[id] {
			return fmt.Errorf("model catalog has an invalid or duplicate id %q", id)
		}
		seen[id] = true
		options = append(options, ModelOption{ID: id, Name: name, Default: def})
		return nil
	}
	if provider == "claude" {
		for _, m := range envelope.Models {
			if err := add(m.ID, m.Name, m.ID == "default"); err != nil {
				return nil, err
			}
		}
	} else {
		for _, m := range envelope.Data {
			if m.Hidden {
				continue
			}
			if err := add(m.ID, m.Name, m.Default); err != nil {
				return nil, err
			}
		}
	}
	if len(options) == 0 {
		return nil, fmt.Errorf("%s returned no selectable models", provider)
	}
	return options, nil
}
