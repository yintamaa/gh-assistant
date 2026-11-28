package agents

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"time"
)

// Task is one agent call.
type Task struct {
	Role   string
	Dir    string // working directory; the agent is confined to it
	Prompt string // sent on stdin, never as an argument
	Schema []byte // JSON Schema for the structured answer
	// Write lets the agent modify files in Dir (implement); otherwise the
	// agent runs read-only (triage, review, reply).
	Write   bool
	Timeout time.Duration
}

// Attempt is the outcome of one agent in a pool.
type Attempt struct {
	Agent string
	OK    bool
	Quota bool
	Error string
	Log   string
}

// Runner runs agent CLIs non-interactively and keeps one log file per call.
type Runner struct {
	LogDir string
	seq    int
}

// ErrAllFailed means every pool entry failed.
var ErrAllFailed = errors.New("every agent in the pool failed")

var quotaRe = regexp.MustCompile(`(?i)rate.?limit|quota|usage limit|too many requests|\b429\b|overloaded|credit balance`)

// Run tries execs in order until one returns a valid structured answer.
func (r *Runner) Run(ctx context.Context, execs []Execution, t Task) (json.RawMessage, Execution, []Attempt, error) {
	var attempts []Attempt
	for _, e := range execs {
		out, log, err := r.runOne(ctx, e, t)
		a := Attempt{Agent: e.String(), OK: err == nil, Log: log}
		if err != nil {
			a.Error = err.Error()
			a.Quota = quotaRe.MatchString(err.Error())
			attempts = append(attempts, a)
			if ctx.Err() != nil {
				return nil, Execution{}, attempts, ctx.Err()
			}
			continue
		}
		attempts = append(attempts, a)
		return out, e, attempts, nil
	}
	return nil, Execution{}, attempts, ErrAllFailed
}

func (r *Runner) logPath(role string) string {
	if r.LogDir == "" {
		return ""
	}
	r.seq++
	return filepath.Join(r.LogDir, fmt.Sprintf("%s-%s-%d.log", time.Now().UTC().Format("20060102T150405"), role, r.seq))
}

func (r *Runner) runOne(ctx context.Context, e Execution, t Task) (json.RawMessage, string, error) {
	if e.Command == "" || !ValidModelID(e.Model) {
		return nil, "", fmt.Errorf("execution %s is not pinned to a program and model", e)
	}
	timeout := t.Timeout
	if timeout <= 0 {
		timeout = 30 * time.Minute
	}
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	switch e.Provider {
	case "codex":
		return r.codex(ctx, e, t)
	case "claude":
		return r.claude(ctx, e, t)
	}
	return nil, "", fmt.Errorf("unsupported provider %q", e.Provider)
}

// run executes command with the prompt on stdin, writing combined output to
// a log file.
func (r *Runner) run(ctx context.Context, role, dir, command string, args []string, stdin string) ([]byte, string, error) {
	cmd := exec.CommandContext(ctx, command, args...)
	cmd.Dir = dir
	cmd.WaitDelay = 5 * time.Second
	cmd.Stdin = strings.NewReader(stdin)
	var stdout, stderr bytes.Buffer
	cmd.Stdout, cmd.Stderr = &stdout, &stderr
	err := cmd.Run()
	log := r.logPath(role)
	if log != "" {
		if mkErr := os.MkdirAll(filepath.Dir(log), 0o700); mkErr == nil {
			var b bytes.Buffer
			fmt.Fprintf(&b, "$ %s %s\n(dir %s)\n--- stdout ---\n", filepath.Base(command), strings.Join(args, " "), dir)
			b.Write(stdout.Bytes())
			b.WriteString("\n--- stderr ---\n")
			b.Write(stderr.Bytes())
			_ = os.WriteFile(log, b.Bytes(), 0o600)
		}
	}
	if err != nil {
		if ctx.Err() != nil {
			return stdout.Bytes(), log, fmt.Errorf("%s timed out: %w", filepath.Base(command), ctx.Err())
		}
		msg := strings.TrimSpace(stderr.String())
		if msg == "" {
			msg = strings.TrimSpace(stdout.String())
		}
		if len(msg) > 1500 {
			msg = msg[len(msg)-1500:]
		}
		return stdout.Bytes(), log, fmt.Errorf("%s failed: %w: %s", filepath.Base(command), err, msg)
	}
	return stdout.Bytes(), log, nil
}

// codexArgs builds `codex exec` arguments. The sandbox is workspace-write
// (writes limited to the working directory) for implement and read-only
// otherwise; the answer is read from --output-last-message.
func codexArgs(e Execution, t Task, schemaPath, outPath string) []string {
	sandbox := "read-only"
	if t.Write {
		sandbox = "workspace-write"
	}
	args := []string{"exec", "--model", e.Model, "--sandbox", sandbox, "--cd", t.Dir, "--skip-git-repo-check", "--ephemeral",
		"--output-schema", schemaPath, "--output-last-message", outPath}
	if e.Effort != "" {
		args = append(args, "-c", "model_reasoning_effort="+strconv.Quote(e.Effort))
	}
	return append(args, "-")
}

func (r *Runner) codex(ctx context.Context, e Execution, t Task) (json.RawMessage, string, error) {
	tmp, err := os.MkdirTemp("", "gh-assistant-codex-*")
	if err != nil {
		return nil, "", err
	}
	defer os.RemoveAll(tmp)
	schemaPath, outPath := filepath.Join(tmp, "schema.json"), filepath.Join(tmp, "answer.json")
	if err := os.WriteFile(schemaPath, t.Schema, 0o600); err != nil {
		return nil, "", err
	}
	_, log, err := r.run(ctx, t.Role, t.Dir, e.Command, codexArgs(e, t, schemaPath, outPath), t.Prompt)
	if err != nil {
		return nil, log, err
	}
	answer, err := os.ReadFile(outPath)
	if err != nil {
		return nil, log, fmt.Errorf("codex wrote no answer: %w", err)
	}
	return validJSON(answer, log)
}

// claudeRunArgs builds `claude -p` arguments. Tools are limited to file access
// for read-only roles; implement also gets Edit/Write and Bash so it can run
// tests. Session persistence is off so every call is a fresh session.
func claudeRunArgs(e Execution, t Task) []string {
	tools := "Read,Glob,Grep"
	if t.Write {
		tools = "Read,Glob,Grep,Edit,Write,Bash"
	}
	args := []string{"-p", "--model", e.Model, "--output-format", "json", "--json-schema", string(t.Schema),
		"--permission-mode", "dontAsk", "--allowedTools", tools, "--no-session-persistence"}
	if e.Effort != "" {
		args = append(args, "--effort", e.Effort)
	}
	return args
}

func (r *Runner) claude(ctx context.Context, e Execution, t Task) (json.RawMessage, string, error) {
	out, log, err := r.run(ctx, t.Role, t.Dir, e.Command, claudeRunArgs(e, t), t.Prompt)
	if err != nil {
		return nil, log, err
	}
	var res struct {
		Type       string          `json:"type"`
		Subtype    string          `json:"subtype"`
		IsError    bool            `json:"is_error"`
		Result     string          `json:"result"`
		Structured json.RawMessage `json:"structured_output"`
	}
	if err := json.Unmarshal(out, &res); err != nil {
		return nil, log, fmt.Errorf("decode claude result: %w", err)
	}
	if res.Type != "result" || res.Subtype != "success" || res.IsError {
		return nil, log, fmt.Errorf("claude did not succeed: %s %s", res.Subtype, truncate(res.Result, 500))
	}
	if len(res.Structured) == 0 || string(res.Structured) == "null" {
		return validJSON([]byte(res.Result), log)
	}
	return validJSON(res.Structured, log)
}

func validJSON(b []byte, log string) (json.RawMessage, string, error) {
	b = bytes.TrimSpace(b)
	if !json.Valid(b) || len(b) == 0 || b[0] != '{' {
		return nil, log, fmt.Errorf("agent answer is not a JSON object: %s", truncate(string(b), 300))
	}
	return json.RawMessage(b), log, nil
}

func truncate(s string, n int) string {
	if len(s) <= n {
		return s
	}
	return s[:n] + "…"
}

// ReviewFinding is one finding parsed from `codex review`.
type ReviewFinding struct {
	Severity string
	Title    string
	File     string
	Line     int
	Detail   string
}

// CodexReview runs `codex review --base <base>` in dir and parses the
// findings it prints.
func (r *Runner) CodexReview(ctx context.Context, e Execution, dir, base string, timeout time.Duration) ([]ReviewFinding, string, error) {
	if e.Provider != "codex" || e.Command == "" || !ValidModelID(e.Model) {
		return nil, "", fmt.Errorf("codex review needs a pinned codex execution")
	}
	if timeout <= 0 {
		timeout = 30 * time.Minute
	}
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	args := []string{"review", "--base", base, "-c", "model=" + strconv.Quote(e.Model)}
	if e.Effort != "" {
		args = append(args, "-c", "model_reasoning_effort="+strconv.Quote(e.Effort))
	}
	out, log, err := r.run(ctx, "review", dir, e.Command, args, "")
	if err != nil {
		return nil, log, err
	}
	return ParseCodexReview(string(out)), log, nil
}

var (
	findingRe  = regexp.MustCompile(`^\s*(?:[-*]\s*)?\[(P[0-3])\]\s*(.+?)\s*$`)
	locationRe = regexp.MustCompile(`([\w./-]+\.[A-Za-z0-9]+):(\d+)`)
)

// ParseCodexReview extracts "[P1] title" findings with their following
// detail lines and the first file:line reference.
func ParseCodexReview(out string) []ReviewFinding {
	var findings []ReviewFinding
	var cur *ReviewFinding
	for _, line := range strings.Split(out, "\n") {
		if m := findingRe.FindStringSubmatch(line); m != nil {
			findings = append(findings, ReviewFinding{Severity: m[1], Title: m[2]})
			cur = &findings[len(findings)-1]
			if loc := locationRe.FindStringSubmatch(m[2]); loc != nil {
				cur.File = loc[1]
				cur.Line, _ = strconv.Atoi(loc[2])
			}
			continue
		}
		if cur == nil {
			continue
		}
		trimmed := strings.TrimSpace(line)
		if trimmed == "" {
			continue
		}
		if cur.File == "" {
			if loc := locationRe.FindStringSubmatch(trimmed); loc != nil {
				cur.File = loc[1]
				cur.Line, _ = strconv.Atoi(loc[2])
			}
		}
		if len(cur.Detail) < 2000 {
			if cur.Detail != "" {
				cur.Detail += " "
			}
			cur.Detail += trimmed
		}
	}
	return findings
}
