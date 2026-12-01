package console

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/yintamaa/gh-assistant/internal/agents"
	"github.com/yintamaa/gh-assistant/internal/config"
	"github.com/yintamaa/gh-assistant/internal/pipeline"
	"github.com/yintamaa/gh-assistant/internal/plan"
	"github.com/yintamaa/gh-assistant/internal/profiles"
	"github.com/yintamaa/gh-assistant/internal/state"
)

// apiError carries an HTTP status.
type apiError struct {
	status int
	err    error
}

func (e apiError) Error() string { return e.err.Error() }

func statusErr(status int, format string, args ...any) error {
	return apiError{status, fmt.Errorf(format, args...)}
}

func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(status)
	enc := json.NewEncoder(w)
	// HTML-escaping stays on: "<" in third-party text is sent as <.
	_ = enc.Encode(v)
}

func writeError(w http.ResponseWriter, status int, err error) {
	writeJSON(w, status, map[string]string{"error": err.Error()})
}

// fail maps an error to a status: conflicts (locked job, changed gate or
// config) are 409, validation problems 422.
func fail(w http.ResponseWriter, err error) {
	var ae apiError
	switch {
	case errors.As(err, &ae):
		writeError(w, ae.status, ae.err)
	case errors.Is(err, state.ErrLocked):
		writeError(w, http.StatusConflict, errors.New("the job is being handled by another gh-assistant process (run or watch); try again when it finishes"))
	case errors.Is(err, pipeline.ErrGateChanged), errors.Is(err, pipeline.ErrNoGate), errors.Is(err, config.ErrChanged):
		writeError(w, http.StatusConflict, err)
	case errors.Is(err, os.ErrNotExist):
		writeError(w, http.StatusNotFound, errors.New("not found"))
	default:
		writeError(w, http.StatusInternalServerError, err)
	}
}

func decodeBody(r *http.Request, v any) error {
	dec := json.NewDecoder(r.Body)
	dec.DisallowUnknownFields()
	if err := dec.Decode(v); err != nil {
		return statusErr(http.StatusBadRequest, "bad request body: %v", err)
	}
	if dec.Decode(new(json.RawMessage)) != io.EOF {
		return statusErr(http.StatusBadRequest, "bad request body: trailing data")
	}
	return nil
}

var jobIDRe = regexp.MustCompile(`^[a-z0-9][a-z0-9_-]*-[0-9]+$`)

func (s *Server) route(w http.ResponseWriter, r *http.Request, sess session) {
	p := strings.TrimPrefix(r.URL.Path, "/api")
	get, post := r.Method == http.MethodGet, r.Method == http.MethodPost
	var err error
	switch {
	case get && p == "/session":
		writeJSON(w, http.StatusOK, map[string]any{"version": s.opt.Version, "config": s.short(s.opt.ConfigPath), "home": s.short(s.opt.Home)})
	case get && p == "/overview":
		err = s.overview(w)
	case get && p == "/inbox":
		err = s.inbox(w)
	case get && p == "/watch":
		err = s.watch(w)
	case get && p == "/usage":
		err = s.usageReport(w, r)
	case get && p == "/repos":
		err = s.repos(w)
	case post && p == "/repos/settings":
		err = s.saveSettings(w, r)
	case post && p == "/bind":
		err = s.bindDraft(w, r)
	case post && p == "/bind/save":
		err = s.bindSave(w, r)
	case get && p == "/agents":
		err = s.agentsReport(w, r)
	case post && p == "/agents/pools":
		err = s.savePools(w, r)
	case strings.HasPrefix(p, "/profiles/") && post:
		err = s.saveProfile(w, r, strings.TrimPrefix(p, "/profiles/"))
	case strings.HasPrefix(p, "/jobs/"):
		rest := strings.TrimPrefix(p, "/jobs/")
		id, action, _ := strings.Cut(rest, "/")
		if !jobIDRe.MatchString(id) {
			err = statusErr(http.StatusNotFound, "no job %q", id)
			break
		}
		switch {
		case get && action == "":
			err = s.jobDetail(w, id)
		case get && action == "log":
			err = s.jobLog(w, id, r.URL.Query().Get("name"))
		case post && action == "approve":
			err = s.approve(w, r, id)
		case post && action == "reject":
			err = s.reject(w, r, id)
		case post && action == "resume":
			err = s.resume(w, r, id)
		case post && action == "abandon":
			err = s.abandon(w, r, id)
		default:
			err = statusErr(http.StatusNotFound, "not found")
		}
	default:
		err = statusErr(http.StatusNotFound, "not found")
	}
	if err != nil {
		fail(w, err)
	}
}

// short replaces the user's home directory with ~ in a path shown on the page.
func (s *Server) short(p string) string {
	if h := s.opt.UserHome; h != "" && p != "" {
		if p == h {
			return "~"
		}
		if strings.HasPrefix(p, h+string(filepath.Separator)) {
			return "~" + p[len(h):]
		}
	}
	return p
}

func (s *Server) loadConfig() (*config.Loaded, error) {
	return config.Load(s.opt.ConfigPath)
}

// ---- jobs ----

// gateView is a pending confirm gate with the exact text it approves.
type gateView struct {
	Stage      string    `json:"stage"`
	Kind       string    `json:"kind"`
	Target     string    `json:"target,omitempty"`
	Title      string    `json:"title,omitempty"`
	Body       string    `json:"body,omitempty"`
	Summary    string    `json:"summary"`
	Risk       string    `json:"risk,omitempty"`
	Token      string    `json:"token"`
	Editable   bool      `json:"editable"`
	Edited     bool      `json:"edited,omitempty"`
	PreparedAt time.Time `json:"preparedAt"`
}

// jobView is one card on the board.
type jobView struct {
	ID        string           `json:"id"`
	Repo      string           `json:"repo"`
	Upstream  string           `json:"upstream"`
	Issue     int              `json:"issue"`
	Title     string           `json:"title"`
	Stage     string           `json:"stage"`
	Column    string           `json:"column"`
	Status    string           `json:"status"`
	Reason    string           `json:"reason,omitempty"`
	Outcome   string           `json:"outcome,omitempty"`
	NeedsYou  string           `json:"needsYou,omitempty"` // gate, stopped, prepare
	Gate      *gateView        `json:"gate,omitempty"`
	IssueURL  string           `json:"issueURL,omitempty"`
	PR        int              `json:"pr,omitempty"`
	PRURL     string           `json:"prURL,omitempty"`
	PRSummary *state.PRSummary `json:"prSummary,omitempty"`
	Rounds    int              `json:"reviewRounds,omitempty"`
	Risk      string           `json:"risk,omitempty"` // P0, P1 or P2 once assessed
	CreatedAt time.Time        `json:"createdAt"`
	UpdatedAt time.Time        `json:"updatedAt"`
	Console   *runView         `json:"console,omitempty"`
	Latest    *state.Event     `json:"latest,omitempty"` // the newest event, a board row's second line
	// PRSettled: babysitting a pull request that has nothing left for the
	// agent, so the board files it under waiting on maintainers.
	PRSettled bool `json:"prSettled,omitempty"`
}

// Columns of the board, in order.
var columns = []string{"triage", "claim", "implement", "review", "submit", "babysit", "done"}

func column(j *state.Job) string {
	if j.Terminal() || j.Stage == "done" {
		return "done"
	}
	if j.Stage == "worktree" {
		return "implement"
	}
	return j.Stage
}

func githubURL(u string) string {
	if strings.HasPrefix(u, "https://github.com/") && !strings.ContainsAny(u, " \"'<>\\") {
		return u
	}
	return ""
}

func riskReasons(j *state.Job) []string {
	if j.Risk == nil {
		return nil
	}
	return j.Risk.Reasons
}

func (s *Server) view(j *state.Job) jobView {
	v := jobView{ID: j.ID, Repo: j.Repo, Upstream: j.Upstream, Issue: j.Issue, Title: j.Title, Stage: j.Stage, Column: column(j),
		Status: j.Status, Reason: j.Reason, Outcome: j.Outcome, PR: j.PR, PRURL: githubURL(j.PRURL), Rounds: j.Rounds,
		CreatedAt: j.CreatedAt, UpdatedAt: j.UpdatedAt, Console: s.runs.get(j.ID)}
	if v.Status == "" {
		v.Status = "planned"
	}
	if j.Risk != nil {
		v.Risk = j.Risk.Level
	}
	if profiles.ValidUpstream(j.Upstream) && j.Issue > 0 {
		v.IssueURL = fmt.Sprintf("https://github.com/%s/issues/%d", j.Upstream, j.Issue)
	}
	if j.Babysit != nil {
		v.PRSummary = j.Babysit.PR
		v.PRSettled = j.Stage == "babysit" && j.Status == state.StatusActive && prSettled(j)
	}
	if n := len(j.Events); n > 0 {
		e := j.Events[n-1]
		v.Latest = &e
	}
	if g := pipeline.PendingGate(j); g != nil {
		v.NeedsYou = "gate"
		v.Gate = &gateView{Stage: g.Stage, Kind: g.Kind, Target: g.Target, Title: g.Title, Body: g.Body, Summary: g.Summary, Risk: g.Risk,
			Token: g.Token(), Editable: g.Editable(), Edited: g.Edited, PreparedAt: g.PreparedAt}
	} else if j.Status == state.StatusWaiting && strings.HasPrefix(j.Reason, "waiting for confirmation of ") {
		// Waiting at a gate whose text was never prepared (a job file from
		// an older version): resuming prepares it.
		v.NeedsYou = "prepare"
	} else if j.Status == state.StatusBlocked {
		v.NeedsYou = "stopped"
	}
	return v
}

// prSettled says a babysat pull request has nothing left for the agent
// until a maintainer acts: the last pass read an open PR whose checks all
// passed, that GitHub calls mergeable and where no review asks for changes,
// and that pass is still the latest word on it:
//   - it finished (a pass records the summary when it starts and LastCheck
//     when it ends, so one that failed part way leaves LastCheck behind);
//   - nothing was pushed since the checks were read (a fix pushed in reply
//     to a comment has checks of its own still to run);
//   - no babysit run failed since it (engine.settle notes "error: …"; a
//     pass that failed before reading the PR leaves the old summary).
func prSettled(j *state.Job) bool {
	b := j.Babysit
	if b == nil || b.PR == nil {
		return false
	}
	p := b.PR
	if p.State != "OPEN" || !p.ChecksRead || p.ChecksFailed != 0 || p.ChecksPending != 0 ||
		p.ReviewDecision == "CHANGES_REQUESTED" || p.Mergeable != "MERGEABLE" || b.LastCheck.Before(p.CheckedAt) {
		return false
	}
	for _, in := range j.Intents {
		if in.Kind == "push" && !in.CreatedAt.Before(p.CheckedAt) {
			return false
		}
	}
	for i := len(j.Events) - 1; i >= 0; i-- {
		e := j.Events[i]
		if e.At.Before(p.CheckedAt) {
			break
		}
		if e.Stage == "babysit" && strings.HasPrefix(e.Message, "error: ") {
			return false
		}
	}
	return true
}

type overviewView struct {
	Columns     []string   `json:"columns"`
	Jobs        []jobView  `json:"jobs"`
	Errors      []string   `json:"errors,omitempty"`
	NeedsYou    int        `json:"needsYou"`
	Watch       watchView  `json:"watch"`
	Usage       usageBadge `json:"usage"`
	GeneratedAt time.Time  `json:"generatedAt"`
}

func (s *Server) listJobs() ([]jobView, []string) {
	jobs, errs := s.store().List()
	out := make([]jobView, 0, len(jobs))
	for i := range jobs {
		out = append(out, s.view(&jobs[i]))
	}
	sort.SliceStable(out, func(a, b int) bool { return out[a].UpdatedAt.After(out[b].UpdatedAt) })
	var msgs []string
	for _, e := range errs {
		msgs = append(msgs, s.short(e.Error()))
	}
	return out, msgs
}

func (s *Server) overview(w http.ResponseWriter) error {
	jobs, errs := s.listJobs()
	v := overviewView{Columns: columns, Jobs: jobs, Errors: errs, Watch: s.watchState(false), Usage: s.usageBadge(), GeneratedAt: s.opt.Now().UTC()}
	for _, j := range jobs {
		if j.NeedsYou != "" {
			v.NeedsYou++
		}
	}
	writeJSON(w, http.StatusOK, v)
	return nil
}

func (s *Server) inbox(w http.ResponseWriter) error {
	jobs, errs := s.listJobs()
	out := struct {
		Gates   []jobView `json:"gates"`
		Stopped []jobView `json:"stopped"`
		Prepare []jobView `json:"prepare"`
		Errors  []string  `json:"errors,omitempty"`
	}{Gates: []jobView{}, Stopped: []jobView{}, Prepare: []jobView{}, Errors: errs}
	for _, j := range jobs {
		switch j.NeedsYou {
		case "gate":
			out.Gates = append(out.Gates, j)
		case "stopped":
			out.Stopped = append(out.Stopped, j)
		case "prepare":
			out.Prepare = append(out.Prepare, j)
		}
	}
	writeJSON(w, http.StatusOK, out)
	return nil
}

type stageView struct {
	Stage  string        `json:"stage"`
	State  string        `json:"state"` // done, current, next, skipped
	Events []state.Event `json:"events"`
}

type execView struct {
	Role     string `json:"role"`
	Provider string `json:"provider"`
	Model    string `json:"model"`
	Effort   string `json:"effort,omitempty"`
	Program  string `json:"program,omitempty"`
}

type intentView struct {
	state.Intent
	ReceiptURL string `json:"receiptURL,omitempty"`
}

type attemptView struct {
	state.Attempt
}

type logView struct {
	Name    string    `json:"name"`
	Stage   string    `json:"stage"`
	Role    string    `json:"role"`
	Size    int64     `json:"size"`
	ModTime time.Time `json:"modTime"`
}

type jobDetailView struct {
	jobView
	Branch      string            `json:"branch,omitempty"`
	Worktree    string            `json:"worktree,omitempty"`
	HeadSHA     string            `json:"headSHA,omitempty"`
	ReviewedSHA string            `json:"reviewedSHA,omitempty"`
	Timeline    []stageView       `json:"timeline"`
	Executions  []execView        `json:"executions"`
	Implementer *execView         `json:"implementer,omitempty"`
	Triage      *state.Triage     `json:"triage,omitempty"`
	RiskReasons []string          `json:"riskReasons,omitempty"`
	RoundLimit  int               `json:"reviewRoundLimit,omitempty"`
	Findings    []state.Finding   `json:"findings"`
	Ledger      []intentView      `json:"ledger"`
	Attempts    []attemptView     `json:"attempts"`
	Logs        []logView         `json:"logs"`
	Claim       *state.ClaimState `json:"claim,omitempty"`
	ClaimText   string            `json:"claimText,omitempty"`
	PRTitle     string            `json:"prTitle,omitempty"`
	Summary     string            `json:"summary,omitempty"`
	LastCheck   time.Time         `json:"lastBabysit,omitempty"`
	Handled     int               `json:"handledComments,omitempty"`
	// Usage is the tokens of the job's agent calls; BudgetPerJob is the
	// per-job limit (0 unlimited).
	Usage        agents.Usage `json:"usage"`
	BudgetPerJob int64        `json:"budgetPerJob"`
	// BudgetUsed is what Usage counts against the budget (cache reads only
	// with budget.countCacheReads).
	BudgetUsed       int64 `json:"budgetUsed"`
	CountsCacheReads bool  `json:"countCacheReads"`
}

func execOf(role string, e agents.Execution) execView {
	prog := ""
	if e.Command != "" {
		prog = filepath.Base(e.Command)
	}
	return execView{Role: role, Provider: e.Provider, Model: e.Model, Effort: e.Effort, Program: prog}
}

var logNameRe = regexp.MustCompile(`^[0-9]{8}T[0-9]{6}-([a-z]+)-([0-9]+)\.log$`)

// logStage maps the role in a log file name to the stage it belongs to.
func logStage(role string) string {
	switch role {
	case "triage", "implement", "review":
		return role
	case "verify":
		return "implement"
	case "reply":
		return "submit"
	}
	return "other"
}

func (s *Server) logs(id string) []logView {
	dir := filepath.Join(s.opt.Home, "logs", id)
	entries, err := os.ReadDir(dir)
	out := []logView{}
	if err != nil {
		return out
	}
	for _, e := range entries {
		m := logNameRe.FindStringSubmatch(e.Name())
		if e.IsDir() || m == nil {
			continue
		}
		info, err := e.Info()
		if err != nil {
			continue
		}
		out = append(out, logView{Name: e.Name(), Role: m[1], Stage: logStage(m[1]), Size: info.Size(), ModTime: info.ModTime().UTC()})
	}
	sort.Slice(out, func(a, b int) bool { return out[a].Name < out[b].Name })
	return out
}

func timeline(j *state.Job) []stageView {
	cur := -1
	for i, st := range state.Stages {
		if st == j.Stage {
			cur = i
		}
	}
	out := make([]stageView, 0, len(state.Stages))
	for i, st := range state.Stages {
		sv := stageView{Stage: st, Events: []state.Event{}}
		switch {
		case j.Status == state.StatusDone || i < cur:
			sv.State = "done"
		case i == cur && j.Terminal():
			sv.State = "stopped"
		case i == cur:
			sv.State = "current"
		default:
			sv.State = "next"
		}
		for _, ev := range j.Events {
			if ev.Stage == st {
				sv.Events = append(sv.Events, ev)
			}
		}
		if sv.State == "done" && st == "claim" && j.Claim == nil && j.Intent("claim") == nil {
			sv.State = "skipped"
		}
		out = append(out, sv)
	}
	return out
}

var issueURLRe = regexp.MustCompile(`https://github\.com/[^\s]+`)

func (s *Server) jobDetail(w http.ResponseWriter, id string) error {
	j, err := s.store().Load(id)
	if err != nil {
		return err
	}
	d := jobDetailView{jobView: s.view(&j), Branch: j.Branch, Worktree: s.short(j.Worktree), HeadSHA: j.HeadSHA, ReviewedSHA: j.ReviewedSHA,
		Timeline: timeline(&j), Triage: j.Triage, RiskReasons: riskReasons(&j), Findings: j.Findings, Claim: j.Claim, ClaimText: j.ClaimText, PRTitle: j.PRTitle,
		Summary: j.Summary, Ledger: []intentView{}, Attempts: []attemptView{}, Logs: s.logs(id), Executions: []execView{}}
	if d.Findings == nil {
		d.Findings = []state.Finding{}
	}
	d.Usage = j.Usage()
	if cfg, err := s.loadConfig(); err == nil {
		d.RoundLimit = cfg.Config.Limits.ReviewRounds
		d.BudgetPerJob = cfg.Config.Budget.PerJobTokens
		d.BudgetUsed, d.CountsCacheReads = cfg.Config.Budget.Count(d.Usage), cfg.Config.Budget.CountCacheReads
	} else {
		d.BudgetUsed = d.Usage.Total() - d.Usage.CacheRead
	}
	for _, role := range config.Roles {
		if e, ok := j.Executions[role]; ok {
			d.Executions = append(d.Executions, execOf(role, e))
		}
	}
	if j.Implementer != nil {
		v := execOf("implement", *j.Implementer)
		d.Implementer = &v
	}
	for _, in := range j.Intents {
		iv := intentView{Intent: in}
		if m := issueURLRe.FindString(in.Receipt); m != "" {
			iv.ReceiptURL = githubURL(m)
		}
		d.Ledger = append(d.Ledger, iv)
	}
	for _, a := range j.Attempts {
		if a.LogRef != "" {
			a.LogRef = filepath.Base(a.LogRef)
		}
		d.Attempts = append(d.Attempts, attemptView{a})
	}
	if j.Babysit != nil {
		d.LastCheck, d.Handled = j.Babysit.LastCheck, len(j.Babysit.Handled)
	}
	writeJSON(w, http.StatusOK, d)
	return nil
}

// maxLogTail bounds the log text returned at once.
const maxLogTail = 64 << 10

var ansiRe = regexp.MustCompile(`\x1b\[[0-9;?]*[ -/]*[@-~]`)

func (s *Server) jobLog(w http.ResponseWriter, id, name string) error {
	if !logNameRe.MatchString(name) {
		return statusErr(http.StatusNotFound, "no log %q", name)
	}
	f, err := os.Open(filepath.Join(s.opt.Home, "logs", id, name))
	if err != nil {
		return err
	}
	defer f.Close()
	info, err := f.Stat()
	if err != nil {
		return err
	}
	start := int64(0)
	if info.Size() > maxLogTail {
		start = info.Size() - maxLogTail
	}
	if _, err := f.Seek(start, io.SeekStart); err != nil {
		return err
	}
	b, err := io.ReadAll(io.LimitReader(f, maxLogTail))
	if err != nil {
		return err
	}
	if start > 0 {
		// Start at a line boundary, unless that would leave nothing (one
		// line longer than the window).
		if i := strings.IndexByte(string(b), '\n'); i >= 0 && strings.TrimSpace(string(b[i+1:])) != "" {
			b = b[i+1:]
		}
	}
	text := ansiRe.ReplaceAllString(strings.ToValidUTF8(string(b), "\uFFFD"), "")
	writeJSON(w, http.StatusOK, map[string]any{"name": name, "size": info.Size(), "truncated": start > 0, "text": text})
	return nil
}

// ---- actions ----

// prepareAction loads the config and the job and builds a writing engine;
// it fails fast (no background run) when anything is missing.
func (s *Server) prepareAction(ctx context.Context, id string) (*pipeline.Engine, *state.Job, error) {
	if s.runs.running(id) {
		return nil, nil, statusErr(http.StatusConflict, "an action for %s is already running", id)
	}
	j, err := s.store().Load(id)
	if err != nil {
		return nil, nil, err
	}
	if j.Terminal() {
		return nil, nil, statusErr(http.StatusConflict, "%s is %s", id, j.Status)
	}
	cfg, err := s.loadConfig()
	if err != nil {
		return nil, nil, statusErr(http.StatusUnprocessableEntity, "%v", err)
	}
	if s.opt.Engine == nil {
		return nil, nil, statusErr(http.StatusServiceUnavailable, "actions are not available")
	}
	// The job's lock is what keeps us apart from `run` and `watch`; check it
	// now so a busy job is reported at once instead of from the background.
	unlock, err := s.store().Lock(id)
	if err != nil {
		return nil, nil, err
	}
	unlock()
	eng, err := s.opt.Engine(ctx, cfg)
	if err != nil {
		return nil, nil, statusErr(http.StatusBadGateway, "%v", err)
	}
	eng.Confirm = nil
	return eng, &j, nil
}

func (s *Server) launch(w http.ResponseWriter, id, action string, eng *pipeline.Engine, fn func(ctx context.Context, eng *pipeline.Engine) error) error {
	ok := s.runs.start(s.ctx, id, action, s.opt.Now, func(ctx context.Context, out *tail) error {
		eng.Out = out
		return fn(ctx, eng)
	})
	if !ok {
		return statusErr(http.StatusConflict, "an action for %s is already running", id)
	}
	writeJSON(w, http.StatusAccepted, map[string]any{"started": action, "job": id})
	return nil
}

type approveRequest struct {
	Stage string  `json:"stage"`
	Token string  `json:"token"`
	Title *string `json:"title,omitempty"`
	Body  *string `json:"body,omitempty"`
}

func (s *Server) approve(w http.ResponseWriter, r *http.Request, id string) error {
	var req approveRequest
	if err := decodeBody(r, &req); err != nil {
		return err
	}
	j, err := s.store().Load(id)
	if err != nil {
		return err
	}
	a := pipeline.Approval{Stage: req.Stage, Token: req.Token, Title: req.Title, Body: req.Body}
	if err := pipeline.CheckApproval(&j, a); err != nil {
		if errors.Is(err, pipeline.ErrGateChanged) || errors.Is(err, pipeline.ErrNoGate) {
			return err
		}
		return statusErr(http.StatusUnprocessableEntity, "%v", err)
	}
	eng, _, err := s.prepareAction(r.Context(), id)
	if err != nil {
		return err
	}
	return s.launch(w, id, "approve "+req.Stage, eng, func(ctx context.Context, eng *pipeline.Engine) error {
		fresh := j
		return eng.Approve(ctx, &fresh, a)
	})
}

type reasonRequest struct {
	Token  string `json:"token,omitempty"`
	Reason string `json:"reason"`
}

func checkReason(reason string) (string, error) {
	reason = strings.TrimSpace(strings.ReplaceAll(reason, "\n", " "))
	switch {
	case reason == "":
		return "", statusErr(http.StatusUnprocessableEntity, "give a reason")
	case utf8.RuneCountInString(reason) > 500:
		return "", statusErr(http.StatusUnprocessableEntity, "the reason is longer than 500 characters")
	case strings.Contains(reason, "<!--"):
		return "", statusErr(http.StatusUnprocessableEntity, "the reason must not contain an HTML comment")
	}
	return reason, nil
}

func (s *Server) reject(w http.ResponseWriter, r *http.Request, id string) error {
	var req reasonRequest
	if err := decodeBody(r, &req); err != nil {
		return err
	}
	reason, err := checkReason(req.Reason)
	if err != nil {
		return err
	}
	if s.runs.running(id) {
		return statusErr(http.StatusConflict, "an action for %s is already running", id)
	}
	j, err := s.store().Load(id)
	if err != nil {
		return err
	}
	cfg, err := s.loadConfig()
	if err != nil {
		return statusErr(http.StatusUnprocessableEntity, "%v", err)
	}
	// Rejecting writes nothing to GitHub: an engine without a writer does.
	eng := &pipeline.Engine{Cfg: cfg, Store: s.store(), Now: s.opt.Now}
	if err := eng.Reject(&j, req.Token, reason); err != nil {
		return err
	}
	writeJSON(w, http.StatusOK, s.view(&j))
	return nil
}

func (s *Server) resume(w http.ResponseWriter, r *http.Request, id string) error {
	var req struct{}
	if err := decodeBody(r, &req); err != nil {
		return err
	}
	eng, j, err := s.prepareAction(r.Context(), id)
	if err != nil {
		return err
	}
	if j.Status != state.StatusBlocked && j.Status != state.StatusWaiting {
		return statusErr(http.StatusConflict, "%s is %s; only a stopped or waiting job can be resumed", id, j.Status)
	}
	return s.launch(w, id, "resume", eng, func(ctx context.Context, eng *pipeline.Engine) error {
		return eng.Resume(ctx, j)
	})
}

func (s *Server) abandon(w http.ResponseWriter, r *http.Request, id string) error {
	var req reasonRequest
	if err := decodeBody(r, &req); err != nil {
		return err
	}
	reason, err := checkReason(req.Reason)
	if err != nil {
		return err
	}
	eng, j, err := s.prepareAction(r.Context(), id)
	if err != nil {
		return err
	}
	return s.launch(w, id, "abandon", eng, func(ctx context.Context, eng *pipeline.Engine) error {
		return eng.Abandon(ctx, j, reason)
	})
}

// ---- watch ----

type watchView struct {
	Found   bool               `json:"found"`
	Running bool               `json:"running"`
	Status  *state.WatchStatus `json:"status,omitempty"`
	Error   string             `json:"error,omitempty"`
}

func (s *Server) watchState(full bool) watchView {
	st, ok, err := s.store().LoadWatch()
	v := watchView{Found: ok}
	if err != nil {
		v.Error = s.short(err.Error())
		return v
	}
	if !ok {
		return v
	}
	v.Running = st.Running(s.opt.Now())
	if !full {
		st.Candidates, st.Errors = nil, nil
	}
	v.Status = &st
	return v
}

func (s *Server) watch(w http.ResponseWriter) error {
	v := s.watchState(true)
	out := struct {
		watchView
		Config *config.Watch `json:"config,omitempty"`
		Repos  []string      `json:"repos,omitempty"`
	}{watchView: v}
	if cfg, err := s.loadConfig(); err == nil {
		out.Config, out.Repos = &cfg.Config.Watch, cfg.Config.Repos
	}
	writeJSON(w, http.StatusOK, out)
	return nil
}

// ---- repos ----

type gateSetting struct {
	Stage   string `json:"stage"`
	Value   string `json:"value"`
	Default string `json:"default"`
	CanOff  bool   `json:"canOff"`
}

type profileView struct {
	profiles.Profile
	Listed     bool `json:"listed"`
	ActiveJobs int  `json:"activeJobs"`
}

func (s *Server) repos(w http.ResponseWriter) error {
	_, version, err := config.ReadVersion(s.opt.ConfigPath)
	if err != nil {
		return err
	}
	out := struct {
		Version             string        `json:"version"`
		Config              string        `json:"config"`
		Error               string        `json:"error,omitempty"`
		Gates               []gateSetting `json:"gates"`
		ActiveClaimsPerRepo int           `json:"activeClaimsPerRepo"`
		ReviewRounds        int           `json:"reviewRounds"`
		VerifyEditable      bool          `json:"verifyEditable"`
		Profiles            []profileView `json:"profiles"`
	}{Version: version, Config: s.short(s.opt.ConfigPath), Gates: []gateSetting{}, Profiles: []profileView{}, VerifyEditable: !s.opt.Remote}
	cfg, err := s.loadConfig()
	if err != nil {
		out.Error = s.short(err.Error())
		writeJSON(w, http.StatusOK, out)
		return nil
	}
	for _, st := range state.Stages {
		out.Gates = append(out.Gates, gateSetting{Stage: st, Value: cfg.GateFor(st), Default: config.DefaultGates[st], CanOff: !noOff[st]})
	}
	out.ActiveClaimsPerRepo, out.ReviewRounds = cfg.Config.Limits.ActiveClaimsPerRepo, cfg.Config.Limits.ReviewRounds
	listed := map[string]bool{}
	for _, r := range cfg.Config.Repos {
		listed[r] = true
	}
	active := map[string]int{}
	jobs, _ := s.store().List()
	for _, j := range jobs {
		if !j.Terminal() {
			active[j.Repo]++
		}
	}
	ids := make([]string, 0, len(cfg.Profiles))
	for id := range cfg.Profiles {
		ids = append(ids, id)
	}
	sort.Strings(ids)
	for _, id := range ids {
		p := cfg.Profiles[id]
		p.Checkout = s.short(p.Checkout)
		out.Profiles = append(out.Profiles, profileView{Profile: p, Listed: listed[id], ActiveJobs: active[id]})
	}
	writeJSON(w, http.StatusOK, out)
	return nil
}

// noOff are the stages whose gate cannot be off (config validation agrees).
var noOff = map[string]bool{"worktree": true, "implement": true, "review": true, "done": true}

func (s *Server) saveSettings(w http.ResponseWriter, r *http.Request) error {
	var req struct {
		Version             string            `json:"version"`
		Gates               map[string]string `json:"gates"`
		ActiveClaimsPerRepo *int              `json:"activeClaimsPerRepo,omitempty"`
	}
	if err := decodeBody(r, &req); err != nil {
		return err
	}
	return s.update(w, req.Version, func(c *config.Config) error {
		for stage, g := range req.Gates {
			if _, ok := config.DefaultGates[stage]; !ok {
				return fmt.Errorf("unknown stage %q", stage)
			}
			if c.Gates == nil {
				c.Gates = map[string]string{}
			}
			if g == config.DefaultGates[stage] {
				delete(c.Gates, stage) // keep the file minimal
			} else {
				c.Gates[stage] = g
			}
		}
		if len(c.Gates) == 0 {
			c.Gates = nil
		}
		if req.ActiveClaimsPerRepo != nil {
			if *req.ActiveClaimsPerRepo < 0 || *req.ActiveClaimsPerRepo > 100 {
				return fmt.Errorf("activeClaimsPerRepo must be between 0 and 100")
			}
			c.Limits.ActiveClaimsPerRepo = *req.ActiveClaimsPerRepo
		}
		return nil
	})
}

// update saves an edit through config.Update; validation errors are 422.
func (s *Server) update(w http.ResponseWriter, version string, fn func(*config.Config) error) error {
	v, err := config.Update(s.opt.ConfigPath, version, fn)
	if err != nil {
		if errors.Is(err, config.ErrChanged) {
			return err
		}
		return statusErr(http.StatusUnprocessableEntity, "%s", s.short(err.Error()))
	}
	writeJSON(w, http.StatusOK, map[string]string{"version": v})
	return nil
}

var profileIDRe = regexp.MustCompile(`^[a-z0-9][a-z0-9_-]*$`)

func (s *Server) saveProfile(w http.ResponseWriter, r *http.Request, id string) error {
	if !profileIDRe.MatchString(id) {
		return statusErr(http.StatusNotFound, "no profile %q", id)
	}
	var req struct {
		Version string `json:"version"`
		config.ProfileEdit
	}
	if err := decodeBody(r, &req); err != nil {
		return err
	}
	if req.Verify != nil && s.opt.Remote {
		// Verify commands run as shell commands; a console reachable from
		// other machines must not be a way to set them.
		return statusErr(http.StatusForbidden, "verify commands can only be edited in the config file while the console accepts remote connections")
	}
	for _, list := range []*[]string{req.ScanPaths, req.ScanKeywords, req.Verify} {
		if list != nil && len(*list) > 50 {
			return statusErr(http.StatusUnprocessableEntity, "at most 50 entries per list")
		}
	}
	if req.ClaimTemplate != nil && len(*req.ClaimTemplate) > 4000 {
		return statusErr(http.StatusUnprocessableEntity, "the claim template is longer than 4000 bytes")
	}
	return s.update(w, req.Version, func(c *config.Config) error { return config.EditProfile(c, id, req.ProfileEdit) })
}

func (s *Server) bindDraft(w http.ResponseWriter, r *http.Request) error {
	var req struct {
		Upstream string `json:"upstream"`
		ID       string `json:"id,omitempty"`
	}
	if err := decodeBody(r, &req); err != nil {
		return err
	}
	req.Upstream = strings.TrimSpace(strings.TrimSuffix(strings.TrimPrefix(strings.TrimSpace(req.Upstream), "https://github.com/"), ".git"))
	if !profiles.ValidUpstream(req.Upstream) {
		return statusErr(http.StatusUnprocessableEntity, "%q must be owner/name", req.Upstream)
	}
	if req.ID != "" && !profileIDRe.MatchString(req.ID) {
		return statusErr(http.StatusUnprocessableEntity, "id %q must be lowercase letters, digits, - or _", req.ID)
	}
	if s.opt.Bind == nil {
		return statusErr(http.StatusServiceUnavailable, "bind is not available")
	}
	cfg, err := s.loadConfig()
	if err != nil {
		return statusErr(http.StatusUnprocessableEntity, "%s", s.short(err.Error()))
	}
	ctx, cancel := context.WithTimeout(r.Context(), 2*time.Minute)
	defer cancel()
	d, err := s.opt.Bind(ctx, cfg, req.Upstream, req.ID)
	if err != nil {
		return statusErr(http.StatusBadGateway, "%v", err)
	}
	id, err := randomHex(12)
	if err != nil {
		return err
	}
	s.drafts.put(id, d, s.opt.Now())
	shown := *d
	shown.Checkout = s.short(d.Checkout)
	_, exists := cfg.Profiles[d.Profile.ID]
	_, version, _ := config.ReadVersion(s.opt.ConfigPath)
	writeJSON(w, http.StatusOK, map[string]any{"draftID": id, "draft": shown, "exists": exists, "version": version})
	return nil
}

func (s *Server) bindSave(w http.ResponseWriter, r *http.Request) error {
	var req struct {
		DraftID string `json:"draftID"`
		Version string `json:"version"`
	}
	if err := decodeBody(r, &req); err != nil {
		return err
	}
	d := s.drafts.take(req.DraftID, s.opt.Now())
	if d == nil {
		return statusErr(http.StatusConflict, "the draft expired; draft it again")
	}
	if s.opt.Remote && len(d.Profile.Verify) > 0 {
		// The draft's verify commands come from the repository's docs and
		// would run as shell commands; a remote session cannot add them.
		return statusErr(http.StatusForbidden, "this draft has verify commands; save it with `gh assistant bind %s --write` on this machine while the console accepts remote connections", d.Profile.Upstream)
	}
	if err := s.update(w, req.Version, func(c *config.Config) error { return config.AddProfileTo(c, d.Profile) }); err != nil {
		return err
	}
	s.drafts.drop(req.DraftID)
	return nil
}

// ---- agents ----

type agentsView struct {
	plan.AgentsReport
	Version  string            `json:"version"`
	Detected time.Time         `json:"detectedAt"`
	Pools    map[string]string `json:"pools"`
}

func (s *Server) agentsReport(w http.ResponseWriter, r *http.Request) error {
	if s.opt.Catalogs == nil {
		return statusErr(http.StatusServiceUnavailable, "agent detection is not available")
	}
	catalogs, at := s.agents.get(s.opt.Catalogs, r.URL.Query().Get("refresh") == "1", s.opt.Now())
	_, version, err := config.ReadVersion(s.opt.ConfigPath)
	if err != nil {
		return err
	}
	cfg, cfgErr := s.loadConfig()
	rep := plan.Agents(r.Context(), catalogs, cfg, cfgErr)
	for i := range rep.Providers {
		if rep.Providers[i].Command != "" {
			rep.Providers[i].Command = s.short(rep.Providers[i].Command)
		}
	}
	rep.Config = s.short(rep.Config)
	rep.Error = s.short(rep.Error)
	for i := range rep.Roles {
		for k := range rep.Roles[i].Entries {
			if e := rep.Roles[i].Entries[k].Execution; e != nil {
				c := *e
				c.Command = s.short(c.Command)
				rep.Roles[i].Entries[k].Execution = &c
			}
		}
		if p := rep.Roles[i].Pinned; p != nil {
			c := *p
			c.Command = s.short(c.Command)
			rep.Roles[i].Pinned = &c
		}
	}
	pools := map[string]string{}
	if cfg != nil {
		for _, role := range config.Roles {
			pools[role] = cfg.Config.Agents[role]
		}
	}
	writeJSON(w, http.StatusOK, agentsView{AgentsReport: rep, Version: version, Detected: at, Pools: pools})
	return nil
}

func (s *Server) savePools(w http.ResponseWriter, r *http.Request) error {
	var req struct {
		Version        string            `json:"version"`
		Pools          map[string]string `json:"pools"`
		AcceptWarnings bool              `json:"acceptWarnings"`
	}
	if err := decodeBody(r, &req); err != nil {
		return err
	}
	edit := func(c *config.Config) error {
		for role, pool := range req.Pools {
			pool = strings.TrimSpace(pool)
			if len(pool) > 1000 {
				return fmt.Errorf("agents.%s is too long", role)
			}
			if pool == "" {
				delete(c.Agents, role)
			} else {
				c.Agents[role] = pool
			}
		}
		return nil
	}
	// Validate with the config parser first (pool syntax, effort, review
	// independence), then against the live catalogs.
	l, err := config.Preview(s.opt.ConfigPath, req.Version, edit)
	if err != nil {
		if errors.Is(err, config.ErrChanged) {
			return err
		}
		return statusErr(http.StatusUnprocessableEntity, "%s", s.short(err.Error()))
	}
	warnings := append([]string{}, l.Warnings...)
	if s.opt.Catalogs != nil {
		catalogs, _ := s.agents.get(s.opt.Catalogs, false, s.opt.Now())
		for _, rp := range plan.ResolveRoles(r.Context(), catalogs, l) {
			for _, e := range rp.Entries {
				if e.Execution == nil {
					warnings = append(warnings, fmt.Sprintf("agents.%s: %s is unavailable: %s", rp.Role, e.Ref, s.short(e.Error)))
				}
			}
		}
	}
	if len(warnings) > 0 && !req.AcceptWarnings {
		writeJSON(w, http.StatusConflict, map[string]any{"error": "the pools have warnings; save anyway to accept them", "warnings": warnings})
		return nil
	}
	v, err := config.Update(s.opt.ConfigPath, req.Version, edit)
	if err != nil {
		if errors.Is(err, config.ErrChanged) {
			return err
		}
		return statusErr(http.StatusUnprocessableEntity, "%s", s.short(err.Error()))
	}
	writeJSON(w, http.StatusOK, map[string]any{"version": v, "warnings": warnings})
	return nil
}
