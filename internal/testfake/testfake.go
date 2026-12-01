// Package testfake provides fake gh, codex and claude executables for tests
// that drive the real pipeline. It is imported only by _test files.
//
// The test binary re-executes itself as the fake (GHA_FAKE=gh|codex|claude)
// through small shell scripts placed first on PATH (see Install); a test
// package's TestMain calls Dispatch first. GitHub state lives in a JSON
// "world" file; agent behaviour in an "agents" file. Real git is used for
// everything local, with bare repositories standing in for the upstream and
// the fork.
package testfake

import (
	"encoding/json"
	"fmt"
	"io"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"
)

// Dispatch runs the fake named by GHA_FAKE and exits; without it, it
// returns and the tests run.
func Dispatch() {
	switch os.Getenv("GHA_FAKE") {
	case "gh":
		os.Exit(fakeGH(os.Args[1:]))
	case "codex":
		os.Exit(fakeAgent("codex", os.Args[1:]))
	case "claude":
		os.Exit(fakeAgent("claude", os.Args[1:]))
	}
}

// Install writes gh, codex and claude scripts into root/bin that re-execute
// the test binary as the fakes, puts them first on PATH, isolates git from
// the user's config and points the world and agents files into root. It
// returns the bin directory.
func Install(t testing.TB, root string) string {
	t.Helper()
	bin := filepath.Join(root, "bin")
	if err := os.MkdirAll(bin, 0o755); err != nil {
		t.Fatal(err)
	}
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"gh", "codex", "claude"} {
		script := "#!/bin/sh\nGHA_FAKE=" + name + " exec '" + exe + "' \"$@\"\n"
		if err := os.WriteFile(filepath.Join(bin, name), []byte(script), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
	t.Setenv("GIT_CONFIG_GLOBAL", filepath.Join(root, "gitconfig"))
	t.Setenv("GIT_CONFIG_NOSYSTEM", "1")
	t.Setenv("GHA_WORLD", filepath.Join(root, "world.json"))
	t.Setenv("GHA_AGENTS", filepath.Join(root, "agents.json"))
	// The fakes' session logs (codex review) and the usage index read these,
	// never the user's own.
	t.Setenv("CODEX_HOME", filepath.Join(root, "codex-home"))
	t.Setenv("CLAUDE_CONFIG_DIR", filepath.Join(root, "claude-home"))
	return bin
}

// WriteWorld replaces the fake GitHub state.
func WriteWorld(t testing.TB, w World) {
	t.Helper()
	data, _ := json.Marshal(w)
	if err := os.WriteFile(os.Getenv("GHA_WORLD"), data, 0o600); err != nil {
		t.Fatal(err)
	}
}

// ReadWorld returns the fake GitHub state.
func ReadWorld(t testing.TB) World {
	t.Helper()
	var w World
	data, err := os.ReadFile(os.Getenv("GHA_WORLD"))
	if err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(data, &w); err != nil {
		t.Fatal(err)
	}
	return w
}

// WriteAgents replaces the fake agents' behaviour.
func WriteAgents(t testing.TB, a AgentWorld) {
	t.Helper()
	data, _ := json.Marshal(a)
	if err := os.WriteFile(os.Getenv("GHA_AGENTS"), data, 0o600); err != nil {
		t.Fatal(err)
	}
}

// ReadAgents returns what the fake agents recorded.
func ReadAgents() AgentWorld {
	var a AgentWorld
	data, _ := os.ReadFile(os.Getenv("GHA_AGENTS"))
	_ = json.Unmarshal(data, &a)
	return a
}

// Comment is an issue or PR comment.
type Comment struct {
	ID        int64     `json:"id"`
	Issue     int       `json:"issue"`
	User      string    `json:"user"`
	Body      string    `json:"body"`
	CreatedAt time.Time `json:"createdAt"`
}

// PR is a pull request.
type PR struct {
	Number    int    `json:"number"`
	Head      string `json:"head"`
	HeadOwner string `json:"headOwner"`
	HeadOid   string `json:"headOid"`
	State     string `json:"state"`
	Mergeable string `json:"mergeable"`
	Title     string `json:"title"`
	Body      string `json:"body"`
}

// Check is a check run on a commit.
type Check struct {
	Name       string `json:"name"`
	Conclusion string `json:"conclusion"`
}

// World is the fake GitHub state.
type World struct {
	Viewer     string             `json:"viewer"`
	IssueTitle string             `json:"issueTitle"`
	IssueBody  string             `json:"issueBody"`
	IssueState string             `json:"issueState"`
	Created    time.Time          `json:"created"`
	Comments   []Comment          `json:"comments"`
	PRs        []PR               `json:"prs"`
	Checks     map[string][]Check `json:"checks"`
	BaseSHAs   []string           `json:"baseSHAs"`
	RunLog     string             `json:"runLog"`
	NextID     int64              `json:"nextID"`
	Crash      map[string]bool    `json:"crash"`     // perform the write, then exit non-zero and fail the next reads
	Drop       map[string]bool    `json:"drop"`      // report success without performing the write
	FailReads  int                `json:"failReads"` // fail this many following list reads
	Calls      [][]string         `json:"calls"`
	PRComments []Comment          `json:"prReviewComments"`
}

// AgentWorld scripts the fake agents and records their calls.
type AgentWorld struct {
	Fit bool `json:"fit"`
	// Risk is the triage answer's risk level (default P2); Location the paths
	// it plans to change (default fix.txt).
	Risk     string   `json:"risk,omitempty"`
	Location []string `json:"location,omitempty"`
	// ImplementFile is a file the implement agent also writes, besides fix.txt.
	ImplementFile  string          `json:"implementFile,omitempty"`
	Reviews        []int           `json:"reviews"` // P1 findings per review call
	ReviewCalls    int             `json:"reviewCalls"`
	ImplementCalls int             `json:"implementCalls"`
	Fail           map[string]bool `json:"fail"` // provider -> fail with a quota error
	CommentsAction string          `json:"commentsAction"`
	CommentsReply  string          `json:"commentsReply"`
	Prompts        []string        `json:"prompts"`
	Roles          []string        `json:"roles"`
	// Tokens is the total each call reports (default 1200): codex splits it
	// into input (a third of it cached) and output, claude into input, cache
	// write, cache read and output.
	Tokens int64 `json:"tokens"`
	// Calls counts every agent call.
	Calls int `json:"calls"`
}

func (a *AgentWorld) tokens() int64 {
	if a.Tokens > 0 {
		return a.Tokens
	}
	return 1200
}

// codexUsage is a `codex exec --json` event stream ending in turn.completed.
func codexUsage(n int64) string {
	out := n / 6
	in := n - out
	return fmt.Sprintf(`{"type":"thread.started","thread_id":"fake"}
{"type":"turn.started"}
{"type":"turn.completed","usage":{"input_tokens":%d,"cached_input_tokens":%d,"output_tokens":%d}}
`, in, in/3, out)
}

func claudeUsage(n int64) map[string]any {
	q := n / 6
	return map[string]any{"input_tokens": q, "cache_creation_input_tokens": q, "cache_read_input_tokens": n - 4*q, "output_tokens": 2 * q}
}

// writeReviewSession leaves a codex rollout for a review in dir, as codex
// review does.
func writeReviewSession(n int64, call int) {
	home := os.Getenv("CODEX_HOME")
	if home == "" {
		return
	}
	now := time.Now()
	day := filepath.Join(home, "sessions", now.Format("2006"), now.Format("01"), now.Format("02"))
	if os.MkdirAll(day, 0o700) != nil {
		return
	}
	dir, _ := os.Getwd()
	id := fmt.Sprintf("fake-review-%d-%d", now.UnixNano(), call)
	ts := now.UTC().Format(time.RFC3339Nano)
	out := n / 6
	in := n - out
	body := fmt.Sprintf(`{"timestamp":%q,"type":"session_meta","payload":{"id":%q,"timestamp":%q,"cwd":%q,"source":{"subagent":"review"}}}
{"timestamp":%q,"type":"turn_context","payload":{"cwd":%q,"model":"fake-review-model"}}
{"timestamp":%q,"type":"event_msg","payload":{"type":"token_count","info":{"total_token_usage":{"input_tokens":%d,"cached_input_tokens":0,"output_tokens":%d,"total_tokens":%d}}}}
`, ts, id, ts, dir, ts, dir, ts, in, out, n)
	_ = os.WriteFile(filepath.Join(day, "rollout-"+id+".jsonl"), []byte(body), 0o600)
}

func loadJSON(env string, v any) {
	data, err := os.ReadFile(os.Getenv(env))
	if err == nil {
		_ = json.Unmarshal(data, v)
	}
}

func saveJSON(env string, v any) {
	data, _ := json.MarshalIndent(v, "", " ")
	_ = os.WriteFile(os.Getenv(env), data, 0o600)
}

func flagValue(args []string, name string) string {
	for i, a := range args {
		if a == name && i+1 < len(args) {
			return args[i+1]
		}
		if strings.HasPrefix(a, name+"=") {
			return strings.TrimPrefix(a, name+"=")
		}
	}
	return ""
}

func fakeGH(args []string) int {
	var w World
	loadJSON("GHA_WORLD", &w)
	w.Calls = append(w.Calls, args)
	out, code := w.handle(args)
	saveJSON("GHA_WORLD", &w)
	if code != 0 {
		// Like gh: errors (such as "HTTP 404") go to stderr.
		fmt.Fprintln(os.Stderr, "fake gh error", out)
		return code
	}
	fmt.Print(out)
	return code
}

func (w *World) url(kind string, n int, id int64) string {
	if id != 0 {
		return fmt.Sprintf("https://github.com/example/demo/%s/%d#issuecomment-%d", kind, n, id)
	}
	return fmt.Sprintf("https://github.com/example/demo/%s/%d", kind, n)
}

func (w *World) handle(args []string) (string, int) {
	if len(args) < 2 {
		return "", 1
	}
	switch args[0] + " " + args[1] {
	case "issue comment", "pr comment":
		kind := args[0] + " comment"
		n, _ := strconv.Atoi(args[2])
		body, err := os.ReadFile(flagValue(args, "--body-file"))
		if err != nil {
			return "", 1
		}
		w.NextID++
		id := w.NextID
		if w.Drop[kind] {
			return w.url("issues", n, id) + "\n", 0
		}
		w.Comments = append(w.Comments, Comment{ID: id, Issue: n, User: w.Viewer, Body: string(body), CreatedAt: time.Now().UTC()})
		if w.Crash[kind] {
			delete(w.Crash, kind)
			w.FailReads = 3
			return "", 1
		}
		return w.url("issues", n, id) + "\n", 0
	case "pr create":
		head := flagValue(args, "--head")
		owner, branch, _ := strings.Cut(head, ":")
		body, _ := os.ReadFile(flagValue(args, "--body-file"))
		n := 100 + len(w.PRs)
		if w.Drop["pr create"] {
			return w.url("pull", n, 0) + "\n", 0
		}
		w.PRs = append(w.PRs, PR{Number: n, Head: branch, HeadOwner: owner, State: "OPEN", Mergeable: "MERGEABLE", Title: flagValue(args, "--title"), Body: string(body)})
		if w.Crash["pr create"] {
			delete(w.Crash, "pr create")
			w.FailReads = 3
			return "", 1
		}
		return w.url("pull", n, 0) + "\n", 0
	case "pr list":
		if w.FailReads > 0 {
			w.FailReads--
			return "", 1
		}
		head := flagValue(args, "--head")
		var out []map[string]any
		for _, p := range w.PRs {
			if p.Head == head {
				out = append(out, map[string]any{"number": p.Number, "url": w.url("pull", p.Number, 0), "state": p.State, "baseRefName": "main", "headRefName": p.Head, "headRefOid": p.HeadOid, "headRepositoryOwner": map[string]string{"login": p.HeadOwner}, "body": p.Body})
			}
		}
		b, _ := json.Marshal(out)
		if out == nil {
			b = []byte("[]")
		}
		return string(b), 0
	case "pr view":
		n, _ := strconv.Atoi(args[2])
		for _, p := range w.PRs {
			if p.Number == n {
				b, _ := json.Marshal(map[string]any{"number": n, "url": w.url("pull", n, 0), "state": p.State, "mergeable": p.Mergeable, "mergeStateStatus": "CLEAN", "headRefOid": p.HeadOid, "baseRefName": "main"})
				return string(b), 0
			}
		}
		return "", 1
	case "run view":
		return w.RunLog, 0
	}
	if args[0] != "api" {
		return "", 1
	}
	var endpoint, query string
	vars := map[string]string{}
	for i := 1; i < len(args); i++ {
		switch a := args[i]; a {
		case "-f", "-F":
			i++
			k, v, _ := strings.Cut(args[i], "=")
			if k == "query" {
				query = v
			} else {
				vars[k] = v
			}
		case "-H":
			i++
		case "--paginate":
		default:
			endpoint = a
		}
	}
	switch {
	case endpoint == "user":
		return fmt.Sprintf(`{"login":%q,"id":7}`, w.Viewer), 0
	case endpoint == "graphql" && strings.Contains(query, "issues(states:OPEN"):
		var one map[string]any
		_ = json.Unmarshal([]byte(w.graphqlIssue(1)), &one)
		node := one["data"].(map[string]any)["repository"].(map[string]any)["issue"]
		b, _ := json.Marshal(map[string]any{"data": map[string]any{"repository": map[string]any{"issues": map[string]any{
			"pageInfo": map[string]any{"hasNextPage": false, "endCursor": ""}, "nodes": []any{node}}}}})
		return string(b), 0
	case endpoint == "graphql" && strings.Contains(query, "issue(number:"):
		n, _ := strconv.Atoi(vars["number"])
		return w.graphqlIssue(n), 0
	case strings.HasPrefix(endpoint, "repos/example/demo/issues/") && strings.Contains(endpoint, "/comments"):
		if w.FailReads > 0 {
			w.FailReads--
			return "", 1
		}
		n, _ := strconv.Atoi(strings.Split(strings.TrimPrefix(endpoint, "repos/example/demo/issues/"), "/")[0])
		var out []map[string]any
		for _, c := range w.Comments {
			if c.Issue == n {
				out = append(out, map[string]any{"id": c.ID, "body": c.Body, "html_url": w.url("issues", n, c.ID), "created_at": c.CreatedAt, "user": map[string]string{"login": c.User, "type": "User"}})
			}
		}
		b, _ := json.Marshal(out)
		if out == nil {
			b = []byte("[]")
		}
		return string(b), 0
	case strings.HasPrefix(endpoint, "repos/example/demo/pulls?"):
		if w.FailReads > 0 {
			w.FailReads--
			return "", 1
		}
		head := ""
		if u, err := url.Parse(endpoint); err == nil {
			head = u.Query().Get("head")
		}
		owner, branch, _ := strings.Cut(head, ":")
		out := []map[string]any{}
		for _, p := range w.PRs {
			if p.Head == branch && p.HeadOwner == owner {
				state, merged := "open", any(nil)
				if p.State == "CLOSED" {
					state = "closed"
				}
				if p.State == "MERGED" {
					state, merged = "closed", "2026-11-28T00:00:00Z"
				}
				out = append(out, map[string]any{"number": p.Number, "html_url": w.url("pull", p.Number, 0), "state": state, "merged_at": merged, "body": p.Body,
					"base": map[string]string{"ref": "main"}, "head": map[string]any{"ref": p.Head, "sha": p.HeadOid, "repo": map[string]any{"owner": map[string]string{"login": p.HeadOwner}}}})
			}
		}
		b, _ := json.Marshal(out)
		return string(b), 0
	case strings.HasPrefix(endpoint, "repos/example/demo/commits/") && strings.Contains(endpoint, "/status?"):
		return `{"statuses":[]}`, 0
	case strings.HasPrefix(endpoint, "repos/example/demo/pulls/") && strings.Contains(endpoint, "/comments"):
		b, _ := json.Marshal(w.PRComments)
		if w.PRComments == nil {
			b = []byte("[]")
		}
		return string(b), 0
	case strings.HasPrefix(endpoint, "repos/example/demo/pulls/") && strings.Contains(endpoint, "/reviews"):
		return "[]", 0
	case strings.HasPrefix(endpoint, "repos/example/demo/commits/") && strings.Contains(endpoint, "/check-runs"):
		ref := strings.Split(strings.TrimPrefix(endpoint, "repos/example/demo/commits/"), "/")[0]
		var runs []map[string]any
		for _, c := range w.Checks[ref] {
			runs = append(runs, map[string]any{"name": c.Name, "status": "completed", "conclusion": c.Conclusion, "details_url": "https://github.com/example/demo/actions/runs/42/job/1", "head_sha": ref})
		}
		b, _ := json.Marshal(map[string]any{"check_runs": runs})
		return string(b), 0
	case strings.HasPrefix(endpoint, "repos/example/demo/commits?"):
		var out []map[string]string
		for _, s := range w.BaseSHAs {
			out = append(out, map[string]string{"sha": s})
		}
		b, _ := json.Marshal(out)
		return string(b), 0
	}
	return "gh: HTTP 404: Not Found", 1
}

func (w *World) graphqlIssue(n int) string {
	var comments []map[string]any
	for _, c := range w.Comments {
		if c.Issue == n {
			comments = append(comments, map[string]any{"author": map[string]string{"login": c.User}, "authorAssociation": "NONE", "body": c.Body, "createdAt": c.CreatedAt})
		}
	}
	var closedBy []map[string]any
	for _, p := range w.PRs {
		if strings.Contains(p.Body, fmt.Sprintf("#%d", n)) {
			closedBy = append(closedBy, map[string]any{"number": p.Number, "state": p.State, "url": w.url("pull", p.Number, 0), "repository": map[string]string{"nameWithOwner": "example/demo"}})
		}
	}
	issue := map[string]any{
		"number": n, "title": w.IssueTitle, "url": w.url("issues", n, 0), "body": w.IssueBody, "state": w.IssueState,
		"createdAt": w.Created, "updatedAt": w.Created, "authorAssociation": "NONE", "author": map[string]string{"login": "reporter"},
		"assignees": map[string]any{"nodes": []any{}}, "labels": map[string]any{"nodes": []any{}},
		"comments":                       map[string]any{"totalCount": len(comments), "nodes": comments},
		"closedByPullRequestsReferences": map[string]any{"nodes": closedBy},
		"timelineItems":                  map[string]any{"nodes": []any{}},
	}
	b, _ := json.Marshal(map[string]any{"data": map[string]any{"repository": map[string]any{"issue": issue}}})
	return string(b)
}

// fakeAgent answers by role, recognised from the prompt.
func fakeAgent(provider string, args []string) int {
	var a AgentWorld
	loadJSON("GHA_AGENTS", &a)
	defer saveJSON("GHA_AGENTS", &a)
	a.Calls++
	if len(args) > 0 && args[0] == "review" {
		a.Roles = append(a.Roles, provider+":codex-review")
		writeReviewSession(a.tokens(), a.Calls)
		n := 0
		if a.ReviewCalls < len(a.Reviews) {
			n = a.Reviews[a.ReviewCalls]
		}
		a.ReviewCalls++
		if n <= 0 {
			// Free text without findings: the pipeline confirms it with a
			// structured review (the next review call).
			fmt.Println("Reviewed the change. Looks fine overall.")
			return 0
		}
		for i := 0; i < n; i++ {
			fmt.Printf("- [P1] Off-by-one in fix.txt:%d\n  The fix writes the wrong line.\n", i+1)
		}
		return 0
	}
	prompt, _ := io.ReadAll(os.Stdin)
	p := string(prompt)
	a.Prompts = append(a.Prompts, p)
	if a.Fail[provider] {
		a.Roles = append(a.Roles, provider+":failed")
		// The tokens spent before the failure are still reported.
		if provider == "codex" && hasFlag(args, "--json") {
			fmt.Print(codexUsage(a.tokens()))
		}
		fmt.Fprintln(os.Stderr, "error: usage limit reached (429)")
		return 1
	}
	if provider == "codex" && hasFlag(args, "--json") {
		fmt.Print(codexUsage(a.tokens()))
	}
	dir, _ := os.Getwd()
	if d := flagValue(args, "--cd"); d != "" {
		dir = d
	}
	var answer any
	switch {
	case strings.Contains(p, "You are triaging"):
		a.Roles = append(a.Roles, provider+":triage")
		level, loc := a.Risk, a.Location
		if level == "" {
			level = "P2"
		}
		if loc == nil {
			loc = []string{"fix.txt"}
		}
		answer = map[string]any{"fit": a.Fit, "reason": "small and clear", "location": loc, "size": "S", "plan": "Add a test, then fix it.", "eta": "1 day",
			"risk": level, "riskReason": "the fake agent says " + level}
	case strings.Contains(p, "You are implementing"):
		a.Roles = append(a.Roles, provider+":implement")
		a.ImplementCalls++
		if strings.Contains(p, "Resolve every conflict") {
			data, _ := os.ReadFile(filepath.Join(dir, "fix.txt"))
			var keep []string
			for _, line := range strings.Split(string(data), "\n") {
				if !strings.HasPrefix(line, "<<<<<<< ") && !strings.HasPrefix(line, ">>>>>>> ") && line != "=======" {
					keep = append(keep, line)
				}
			}
			_ = os.WriteFile(filepath.Join(dir, "fix.txt"), []byte(strings.Join(keep, "\n")), 0o644)
			b, _ := json.Marshal(map[string]any{"summary": "resolved", "commitMessage": "", "prTitle": "", "failingTest": "", "testFailedBeforeFix": false, "notes": ""})
			return writeAnswer(provider, args, b, a.tokens())
		}
		f, err := os.OpenFile(filepath.Join(dir, "fix.txt"), os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o644)
		if err != nil {
			return 1
		}
		fmt.Fprintf(f, "fix %d\n", a.ImplementCalls)
		f.Close()
		if a.ImplementFile != "" {
			extra := filepath.Join(dir, a.ImplementFile)
			_ = os.MkdirAll(filepath.Dir(extra), 0o755)
			_ = os.WriteFile(extra, []byte(fmt.Sprintf("change %d\n", a.ImplementCalls)), 0o644)
		}
		answer = map[string]any{"summary": "fixed it", "commitMessage": "fix: handle the bug\n\nAdds a test.", "prTitle": "fix: handle the bug", "failingTest": "test -f fix.txt", "testFailedBeforeFix": true, "notes": ""}
	case strings.Contains(p, "You are an independent reviewer"):
		a.Roles = append(a.Roles, provider+":review")
		n := 0
		if a.ReviewCalls < len(a.Reviews) {
			n = a.Reviews[a.ReviewCalls]
		} else if strings.Contains(p, "git diff") && a.ReviewCalls > 0 && a.ReviewCalls-1 < len(a.Reviews) {
			// Confirmation of a codex review: same verdict as that review.
			n = a.Reviews[a.ReviewCalls-1]
		}
		a.ReviewCalls++
		if n < 0 {
			answer = map[string]any{}
			break
		}
		findings := []map[string]any{}
		for i := 0; i < n; i++ {
			findings = append(findings, map[string]any{"severity": "P1", "title": "bug", "file": "fix.txt", "line": 1, "detail": "wrong"})
		}
		answer = map[string]any{"findings": findings}
	case strings.Contains(p, "Write the pull request description"):
		a.Roles = append(a.Roles, provider+":pr")
		answer = map[string]any{"title": "fix: handle the bug", "body": "## Summary\nFixed.\n\nFixes #1"}
	case strings.Contains(p, "New comments arrived"):
		a.Roles = append(a.Roles, provider+":comments")
		action := a.CommentsAction
		if action == "" {
			action = "none"
		}
		answer = map[string]any{"action": action, "reason": "test", "reply": a.CommentsReply}
	default:
		return 1
	}
	b, _ := json.Marshal(answer)
	return writeAnswer(provider, args, b, a.tokens())
}

func hasFlag(args []string, name string) bool {
	for _, a := range args {
		if a == name {
			return true
		}
	}
	return false
}

func writeAnswer(provider string, args []string, b []byte, tokens int64) int {
	if provider == "codex" {
		if err := os.WriteFile(flagValue(args, "--output-last-message"), b, 0o600); err != nil {
			return 1
		}
		return 0
	}
	res, _ := json.Marshal(map[string]any{"type": "result", "subtype": "success", "is_error": false, "result": "", "structured_output": json.RawMessage(b),
		"usage": claudeUsage(tokens), "num_turns": 3})
	fmt.Println(string(res))
	return 0
}
