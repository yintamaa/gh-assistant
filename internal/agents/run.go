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

// credentialVars are removed from the environment of agents and verify
// commands so they cannot use the user's GitHub credentials.
var credentialVars = map[string]bool{
	"GH_TOKEN": true, "GITHUB_TOKEN": true, "GH_ENTERPRISE_TOKEN": true, "GITHUB_ENTERPRISE_TOKEN": true,
	"SSH_AUTH_SOCK": true, "GIT_ASKPASS": true, "SSH_ASKPASS": true, "GH_CONFIG_DIR": true,
	"GIT_CONFIG_COUNT": true, "GIT_TERMINAL_PROMPT": true,
}

// SafeEnv returns the current environment without GitHub credentials, for
// processes that run third-party code or agents: gh sees an empty config
// directory (so it is not logged in), git has no credential helper, no ssh
// agent and no ssh command, and never prompts. This keeps an agent or a test
// script from pushing or commenting behind the pipeline's back; it is not a
// full sandbox (see the README).
func SafeEnv(emptyDir string) []string {
	var env []string
	for _, kv := range os.Environ() {
		k, _, _ := strings.Cut(kv, "=")
		if credentialVars[k] || strings.HasPrefix(k, "GIT_CONFIG_KEY_") || strings.HasPrefix(k, "GIT_CONFIG_VALUE_") {
			continue
		}
		env = append(env, kv)
	}
	return append(env,
		"GH_CONFIG_DIR="+emptyDir,
		"GIT_TERMINAL_PROMPT=0",
		"GIT_CONFIG_COUNT=2",
		"GIT_CONFIG_KEY_0=credential.helper", "GIT_CONFIG_VALUE_0=",
		"GIT_CONFIG_KEY_1=core.sshCommand", "GIT_CONFIG_VALUE_1=false",
	)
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
		if err == nil && len(t.Schema) > 0 {
			if verr := ValidateAnswer(t.Schema, out); verr != nil {
				err = fmt.Errorf("answer does not match the schema: %w", verr)
			}
		}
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
	empty, err := os.MkdirTemp("", "gh-assistant-noauth-*")
	if err != nil {
		return nil, "", err
	}
	defer os.RemoveAll(empty)
	cmd.Env = SafeEnv(empty)
	cmd.Stdin = strings.NewReader(stdin)
	var stdout, stderr bytes.Buffer
	cmd.Stdout, cmd.Stderr = &stdout, &stderr
	err = cmd.Run()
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
// for read-only roles; implement also gets Edit and Write. Bash is never
// granted: Claude Code has no sandbox that would keep a shell away from the
// user's credentials, so the pipeline runs the verify commands itself.
// Session persistence is off so every call is a fresh session.
func claudeRunArgs(e Execution, t Task) []string {
	tools := "Read,Glob,Grep"
	if t.Write {
		tools = "Read,Glob,Grep,Edit,Write"
	}
	// --tools limits which built-in tools exist at all (--allowedTools only
	// pre-approves); --setting-sources user skips the repository's own
	// .claude settings (hooks would run its commands) and the empty strict
	// MCP config skips its .mcp.json servers.
	args := []string{"-p", "--model", e.Model, "--output-format", "json", "--json-schema", string(t.Schema),
		"--tools", tools, "--allowedTools", tools, "--permission-mode", "dontAsk",
		"--setting-sources", "user", "--strict-mcp-config", "--mcp-config", `{"mcpServers":{}}`,
		"--no-session-persistence"}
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
	answer := res.Structured
	if len(answer) == 0 || string(answer) == "null" {
		answer = json.RawMessage(res.Result)
	}
	return validJSON(answer, log)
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
	// The reviewer never writes, whatever the user's codex defaults say.
	args := []string{"review", "--base", base, "-c", "model=" + strconv.Quote(e.Model), "-c", `sandbox_mode="read-only"`}
	if e.Effort != "" {
		args = append(args, "-c", "model_reasoning_effort="+strconv.Quote(e.Effort))
	}
	out, log, err := r.run(ctx, "review", dir, e.Command, args, "")
	if err != nil {
		return nil, log, err
	}
	findings := ParseCodexReview(string(out))
	if len(findings) == 0 && !CleanVerdict(string(out)) {
		return nil, log, fmt.Errorf("codex review output has neither findings nor a clear \"no issues\" verdict")
	}
	return findings, log, nil
}

var (
	// cleanSentenceRe is a whole sentence that says nothing was found.
	cleanSentenceRe = regexp.MustCompile(`(?i)^(?:overall,?\s+)?(?:no (?:issues|problems|bugs|findings|regressions)(?: (?:were )?(?:found|identified|detected))?|i (?:did not|didn't|could not|couldn't) (?:find|identify|spot) any (?:issues|problems|bugs)(?: in (?:this|the) (?:change|diff))?|nothing to (?:report|flag)|lgtm|(?:the change |this change |it )?looks good(?: to me)?)$`)
	// contrastRe marks a qualified verdict ("no issues in X, but ...").
	contrastRe      = regexp.MustCompile(`(?i)\b(but|however|although|except|apart from|aside from|other than)\b`)
	sentenceSplitRe = regexp.MustCompile(`[.!?\n]+`)
)

// CleanVerdict reports whether review output without findings states, as a
// whole sentence and without qualification, that nothing was found. Mixed or
// unknown output is a failed review, never a clean one.
func CleanVerdict(out string) bool {
	if contrastRe.MatchString(out) {
		return false
	}
	for _, s := range sentenceSplitRe.Split(out, -1) {
		if cleanSentenceRe.MatchString(strings.TrimSpace(strings.Trim(strings.TrimSpace(s), "-*"))) {
			return true
		}
	}
	return false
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
