package agents

import (
	"bufio"
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"
)

// Usage counts the tokens of one agent call, or of many added together. The
// four kinds do not overlap: Input is uncached input, CacheWrite and
// CacheRead are input written to or read from the prompt cache, Output is
// generated text. Reasoning is the part of Output spent on reasoning, when
// the CLI reports it; it is not added again in Total.
type Usage struct {
	Input      int64 `json:"input"`
	CacheWrite int64 `json:"cacheWrite"`
	CacheRead  int64 `json:"cacheRead"`
	Output     int64 `json:"output"`
	Reasoning  int64 `json:"reasoning,omitempty"`
}

// Total is every token the call consumed: input of all three kinds plus
// output.
func (u Usage) Total() int64 { return u.Input + u.CacheWrite + u.CacheRead + u.Output }

// Add adds o to u.
func (u *Usage) Add(o Usage) {
	u.Input += o.Input
	u.CacheWrite += o.CacheWrite
	u.CacheRead += o.CacheRead
	u.Output += o.Output
	u.Reasoning += o.Reasoning
}

// Sub subtracts o from u.
func (u *Usage) Sub(o Usage) {
	u.Input -= o.Input
	u.CacheWrite -= o.CacheWrite
	u.CacheRead -= o.CacheRead
	u.Output -= o.Output
	u.Reasoning -= o.Reasoning
}

// IsZero reports whether nothing was counted.
func (u Usage) IsZero() bool { return u == Usage{} }

// CodexCounts are the fields codex reports in token_count events and in
// `codex exec --json` usage objects. InputTokens includes the cached and
// cache-write input.
type CodexCounts struct {
	Input      int64 `json:"input_tokens"`
	Cached     int64 `json:"cached_input_tokens"`
	CacheWrite int64 `json:"cache_write_input_tokens"`
	Output     int64 `json:"output_tokens"`
	Reasoning  int64 `json:"reasoning_output_tokens"`
}

// Usage converts codex counts to the four kinds.
func (c CodexCounts) Usage() Usage {
	fresh := c.Input - c.Cached - c.CacheWrite
	if fresh < 0 {
		fresh = 0
	}
	return Usage{Input: fresh, CacheWrite: c.CacheWrite, CacheRead: c.Cached, Output: c.Output, Reasoning: c.Reasoning}
}

// Minus returns c - prev field by field, and false when any field went
// down (the counter restarted).
func (c CodexCounts) Minus(prev CodexCounts) (CodexCounts, bool) {
	d := CodexCounts{Input: c.Input - prev.Input, Cached: c.Cached - prev.Cached, CacheWrite: c.CacheWrite - prev.CacheWrite,
		Output: c.Output - prev.Output, Reasoning: c.Reasoning - prev.Reasoning}
	if d.Input < 0 || d.Cached < 0 || d.CacheWrite < 0 || d.Output < 0 || d.Reasoning < 0 {
		return c, false
	}
	return d, true
}

// ClaudeCounts are the usage fields of a Claude message or `claude -p`
// result. They do not overlap.
type ClaudeCounts struct {
	Input      int64 `json:"input_tokens"`
	CacheWrite int64 `json:"cache_creation_input_tokens"`
	CacheRead  int64 `json:"cache_read_input_tokens"`
	Output     int64 `json:"output_tokens"`
}

// Usage converts Claude counts to the four kinds.
func (c ClaudeCounts) Usage() Usage {
	return Usage{Input: c.Input, CacheWrite: c.CacheWrite, CacheRead: c.CacheRead, Output: c.Output}
}

// CodexExecUsage reads the token usage from `codex exec --json` output: the
// last cumulative token_count total when the stream has one, otherwise the
// sum of the turn.completed usage objects. Lines that are not JSON are
// ignored. ok is false when the output reports no usage at all.
func CodexExecUsage(out []byte) (Usage, bool) {
	var sum CodexCounts
	var total *CodexCounts
	found := false
	for _, line := range bytes.Split(out, []byte("\n")) {
		line = bytes.TrimSpace(line)
		if len(line) == 0 || line[0] != '{' || !bytes.Contains(line, []byte("tokens")) {
			continue
		}
		var ev struct {
			Type    string       `json:"type"`
			Usage   *CodexCounts `json:"usage"`
			Payload *struct {
				Type string `json:"type"`
				Info *struct {
					Total *CodexCounts `json:"total_token_usage"`
				} `json:"info"`
			} `json:"payload"`
			Info *struct {
				Total *CodexCounts `json:"total_token_usage"`
			} `json:"info"`
			Msg *struct {
				Type string `json:"type"`
				Info *struct {
					Total *CodexCounts `json:"total_token_usage"`
				} `json:"info"`
			} `json:"msg"`
		}
		if json.Unmarshal(line, &ev) != nil {
			continue
		}
		switch {
		case ev.Type == "turn.completed" && ev.Usage != nil:
			sum.Input += ev.Usage.Input
			sum.Cached += ev.Usage.Cached
			sum.CacheWrite += ev.Usage.CacheWrite
			sum.Output += ev.Usage.Output
			sum.Reasoning += ev.Usage.Reasoning
			found = true
		case ev.Payload != nil && ev.Payload.Type == "token_count" && ev.Payload.Info != nil && ev.Payload.Info.Total != nil:
			total = ev.Payload.Info.Total
		case ev.Type == "token_count" && ev.Info != nil && ev.Info.Total != nil:
			total = ev.Info.Total
		case ev.Msg != nil && ev.Msg.Type == "token_count" && ev.Msg.Info != nil && ev.Msg.Info.Total != nil:
			total = ev.Msg.Info.Total
		}
	}
	if total != nil {
		return total.Usage(), true
	}
	return sum.Usage(), found
}

// claudeResultUsage reads usage from a `claude -p --output-format json`
// result: the per-model totals (which include any helper model) when
// present, otherwise the top-level usage.
func claudeResultUsage(usage *ClaudeCounts, models map[string]claudeModelUsage) (Usage, bool) {
	if len(models) > 0 {
		var u Usage
		for _, m := range models {
			u.Add(Usage{Input: m.Input, CacheWrite: m.CacheWrite, CacheRead: m.CacheRead, Output: m.Output})
		}
		return u, true
	}
	if usage != nil {
		return usage.Usage(), true
	}
	return Usage{}, false
}

// claudeModels is the per-model split of a result, only when it names more
// than one model.
func claudeModels(models map[string]claudeModelUsage) map[string]Usage {
	if len(models) < 2 {
		return nil
	}
	out := make(map[string]Usage, len(models))
	for name, m := range models {
		out[name] = Usage{Input: m.Input, CacheWrite: m.CacheWrite, CacheRead: m.CacheRead, Output: m.Output}
	}
	return out
}

type claudeModelUsage struct {
	Input      int64 `json:"inputTokens"`
	Output     int64 `json:"outputTokens"`
	CacheRead  int64 `json:"cacheReadInputTokens"`
	CacheWrite int64 `json:"cacheCreationInputTokens"`
}

// SessionHash is the stable short hash stored in place of a CLI session ID.
func SessionHash(id string) string {
	if id == "" {
		return ""
	}
	sum := sha256.Sum256([]byte(id))
	return hex.EncodeToString(sum[:6])
}

// CodexHome is $CODEX_HOME or ~/.codex.
func CodexHome() string {
	if h := os.Getenv("CODEX_HOME"); h != "" {
		return h
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return ""
	}
	return filepath.Join(home, ".codex")
}

// ClaudeHome is $CLAUDE_CONFIG_DIR or ~/.claude.
func ClaudeHome() string {
	if h := os.Getenv("CLAUDE_CONFIG_DIR"); h != "" {
		return h
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return ""
	}
	return filepath.Join(home, ".claude")
}

// SamePath reports whether a and b name the same directory, after
// cleaning and resolving symbolic links (macOS temp paths go through
// /private).
func SamePath(a, b string) bool {
	if a == "" || b == "" {
		return false
	}
	if filepath.Clean(a) == filepath.Clean(b) {
		return true
	}
	ra, err1 := filepath.EvalSymlinks(a)
	rb, err2 := filepath.EvalSymlinks(b)
	return err1 == nil && err2 == nil && ra == rb
}

// ReviewUsage adds up the final token totals of the codex sessions that
// started in dir at or after since, read from the rollout logs under
// codexHome/sessions/YYYY/MM/DD. sessions is the comma-separated list of
// their hashes. Message text in the logs is never read into the result.
func ReviewUsage(codexHome, dir string, since time.Time) (u Usage, sessions string, ok bool) {
	if codexHome == "" {
		return Usage{}, "", false
	}
	days := map[string]bool{}
	for _, t := range []time.Time{since, time.Now()} {
		days[t.Format("2006/01/02")] = true
		days[t.UTC().Format("2006/01/02")] = true
	}
	var hashes []string
	for day := range days {
		entries, err := os.ReadDir(filepath.Join(codexHome, "sessions", filepath.FromSlash(day)))
		if err != nil {
			continue
		}
		for _, ent := range entries {
			if ent.IsDir() || !strings.HasSuffix(ent.Name(), ".jsonl") {
				continue
			}
			info, err := ent.Info()
			if err != nil || info.ModTime().Before(since.Add(-2*time.Second)) {
				continue
			}
			id, total, found := codexSessionTotal(filepath.Join(codexHome, "sessions", filepath.FromSlash(day), ent.Name()), dir, since)
			if found {
				u.Add(total)
				hashes = append(hashes, SessionHash(id))
				ok = true
			}
		}
	}
	sort.Strings(hashes)
	return u, strings.Join(hashes, ","), ok
}

// codexSessionTotal returns the session's last cumulative total when the
// rollout at path is a session in dir that started at or after since.
func codexSessionTotal(path, dir string, since time.Time) (string, Usage, bool) {
	f, err := os.Open(path)
	if err != nil {
		return "", Usage{}, false
	}
	defer f.Close()
	r := bufio.NewReaderSize(f, 256<<10)
	var id string
	var total *CodexCounts
	first := true
	for {
		// ReadBytes has no line limit: a long tool output line is read and
		// skipped rather than ending the scan.
		line, err := r.ReadBytes('\n')
		if len(line) == 0 && err != nil {
			break
		}
		if first {
			first = false
			var meta struct {
				Type    string `json:"type"`
				Payload struct {
					ID        string          `json:"id"`
					Cwd       string          `json:"cwd"`
					Timestamp time.Time       `json:"timestamp"`
					Source    json.RawMessage `json:"source"`
				} `json:"payload"`
			}
			if json.Unmarshal(line, &meta) != nil || meta.Type != "session_meta" || !SamePath(meta.Payload.Cwd, dir) ||
				(!meta.Payload.Timestamp.IsZero() && meta.Payload.Timestamp.Before(since.Add(-2*time.Second))) {
				return "", Usage{}, false
			}
			// codex review marks its session as a review subagent; a
			// session that says it is something else (an interactive
			// session someone opened in the same worktree) is not this
			// review's. Older CLIs that record no source are accepted.
			if src := meta.Payload.Source; len(src) > 0 && string(src) != "null" && !bytes.Contains(src, []byte("review")) {
				return "", Usage{}, false
			}
			id = meta.Payload.ID
			continue
		}
		if err != nil {
			break // a partial last line
		}
		if !bytes.Contains(line, []byte(`"token_count"`)) {
			continue
		}
		var ev struct {
			Payload struct {
				Type string `json:"type"`
				Info *struct {
					Total *CodexCounts `json:"total_token_usage"`
				} `json:"info"`
			} `json:"payload"`
		}
		if json.Unmarshal(line, &ev) == nil && ev.Payload.Type == "token_count" && ev.Payload.Info != nil && ev.Payload.Info.Total != nil {
			total = ev.Payload.Info.Total
		}
	}
	// A session that reported no counts yet has unknown usage, not zero.
	if total == nil {
		return id, Usage{}, false
	}
	return id, total.Usage(), true
}
