// Package usage accounts the tokens agent CLIs use on this machine: every
// Claude Code and Codex session log (read-only, incrementally indexed under
// $GH_ASSISTANT_HOME/usage) and gh-assistant's own calls recorded in its job
// files. Only counts, model names, local days, a project name derived from
// the working directory and hashed session IDs are kept; prompt and
// response text is never stored.
package usage

import (
	"bufio"
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"github.com/yintamaa/gh-assistant/internal/agents"
	"github.com/yintamaa/gh-assistant/internal/state"
)

// indexVersion changes when the index format or its derivation changes; an
// index of another version is rebuilt from the logs.
const indexVersion = 1

// dedupHorizon is how long message keys and session totals are kept for
// de-duplication. Lines older than it are counted on a file's first scan
// only, so a log rewritten later does not count its old lines again.
const dedupHorizon = 120 * 24 * time.Hour

// A refresh waits up to lockWaits × lockPause for another one to finish.
const (
	lockWaits = 120
	lockPause = 250 * time.Millisecond
)

// maxLine bounds one log line; longer lines (huge tool output) are skipped.
// A variable so tests can lower it.
var maxLine = 64 << 20

// Provider names.
const (
	Claude = "claude"
	Codex  = "codex"
)

// Row is one aggregate: tokens of one provider and model in one project on
// one local day. Job is set when the session ran inside a gh-assistant job
// worktree, and then Session holds the session hash.
type Row struct {
	Day      string       `json:"d"`
	Provider string       `json:"p"`
	Model    string       `json:"m"`
	Project  string       `json:"r"`
	Job      string       `json:"j,omitempty"`
	Session  string       `json:"s,omitempty"`
	Usage    agents.Usage `json:"u"`
}

func (r Row) key() string {
	return strings.Join([]string{r.Day, r.Provider, r.Model, r.Project, r.Job, r.Session}, "\x00")
}

// fileState is how far a log file has been read.
type fileState struct {
	Size   int64  `json:"size"`
	Mod    int64  `json:"mod"`
	Offset int64  `json:"off"`
	Head   string `json:"head"`
	// Codex files: the session and the context of the lines after Offset.
	Session string `json:"session,omitempty"`
	Model   string `json:"model,omitempty"`
	Project string `json:"project,omitempty"`
	Job     string `json:"job,omitempty"`
}

// claudeSeen is the largest usage counted for one message: input, cache
// write, cache read, output, and the message time (Unix seconds).
type claudeSeen [5]int64

// codexSeen is the largest cumulative total counted for one session.
type codexSeen struct {
	Last agents.CodexCounts `json:"last"`
	At   int64              `json:"at"`
}

// Index is the persisted state of the log scan.
type Index struct {
	Version   int                   `json:"version"`
	UpdatedAt time.Time             `json:"updatedAt"`
	Files     map[string]*fileState `json:"files"`
	Rows      []Row                 `json:"rows"`
	Claude    map[string]claudeSeen `json:"claudeSeen"`
	Codex     map[string]*codexSeen `json:"codexSeen"`

	rowIdx map[string]int
}

// Stats describes one refresh.
type Stats struct {
	Scanned bool     `json:"scanned"`
	Files   int      `json:"files"`
	Changed int      `json:"changed"`
	Bytes   int64    `json:"bytes"`
	Errors  []string `json:"errors,omitempty"`
}

// Options configure a refresh.
type Options struct {
	// Home is gh-assistant's data directory; the index lives in Home/usage.
	Home string
	// ClaudeDir and CodexDir are the CLIs' config directories
	// ($CLAUDE_CONFIG_DIR, $CODEX_HOME); empty uses agents.ClaudeHome and
	// agents.CodexHome.
	ClaudeDir, CodexDir string
	// Jobs attribute sessions inside their worktrees to them.
	Jobs []state.Job
	// MinAge skips the scan when the index is younger than this.
	MinAge time.Duration
	// Now and Loc are the clock and the time zone of days; nil means
	// time.Now and time.Local.
	Now func() time.Time
	Loc *time.Location
}

func (o *Options) fill() {
	if o.ClaudeDir == "" {
		o.ClaudeDir = agents.ClaudeHome()
	}
	if o.CodexDir == "" {
		o.CodexDir = agents.CodexHome()
	}
	if o.Now == nil {
		o.Now = time.Now
	}
	if o.Loc == nil {
		o.Loc = time.Local
	}
}

func indexPath(home string) string { return filepath.Join(home, "usage", "index.json") }

func newIndex() *Index {
	return &Index{Version: indexVersion, Files: map[string]*fileState{}, Claude: map[string]claudeSeen{}, Codex: map[string]*codexSeen{}}
}

func loadIndex(path string) *Index {
	data, err := os.ReadFile(path)
	if err != nil {
		return newIndex()
	}
	ix := newIndex()
	if json.Unmarshal(data, ix) != nil || ix.Version != indexVersion {
		return newIndex()
	}
	if ix.Files == nil {
		ix.Files = map[string]*fileState{}
	}
	if ix.Claude == nil {
		ix.Claude = map[string]claudeSeen{}
	}
	if ix.Codex == nil {
		ix.Codex = map[string]*codexSeen{}
	}
	return ix
}

func (ix *Index) add(r Row) {
	if r.Usage.IsZero() {
		return
	}
	if ix.rowIdx == nil {
		ix.rowIdx = make(map[string]int, len(ix.Rows))
		for i, row := range ix.Rows {
			ix.rowIdx[row.key()] = i
		}
	}
	k := r.key()
	if i, ok := ix.rowIdx[k]; ok {
		ix.Rows[i].Usage.Add(r.Usage)
		return
	}
	ix.rowIdx[k] = len(ix.Rows)
	ix.Rows = append(ix.Rows, r)
}

// Load reads the index without scanning.
func Load(home string) *Index { return loadIndex(indexPath(home)) }

// Refresh brings the index up to date with the session logs and saves it.
// Unchanged files (same size and modification time) are not opened; a
// changed file is read from where the last scan stopped, or from the start
// when it shrank or its first bytes changed. Only complete lines are read,
// so a line still being written is picked up by the next refresh.
func Refresh(opt Options) (*Index, Stats, error) {
	opt.fill()
	path := indexPath(opt.Home)
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return nil, Stats{}, err
	}
	// Another process may be refreshing (the first scan of a large log
	// directory takes seconds): wait for it, then use what it wrote.
	var unlock func()
	var err error
	for i := 0; ; i++ {
		unlock, err = state.LockPath(filepath.Join(filepath.Dir(path), ".lock"))
		if !errors.Is(err, state.ErrLocked) {
			break
		}
		if i >= lockWaits {
			return loadIndex(path), Stats{Errors: []string{"the usage index is being refreshed by another process; showing it as last saved"}}, nil
		}
		time.Sleep(lockPause)
	}
	if err != nil {
		return nil, Stats{}, err
	}
	defer unlock()
	ix := loadIndex(path)
	now := opt.Now()
	if opt.MinAge > 0 && !ix.UpdatedAt.IsZero() && now.Sub(ix.UpdatedAt) < opt.MinAge && now.Sub(ix.UpdatedAt) >= 0 {
		return ix, Stats{}, nil
	}
	sc := &scanner{ix: ix, opt: opt, attr: newAttributor(opt.Jobs), horizon: now.Add(-dedupHorizon).Unix(), present: map[string]bool{}}
	sc.stats.Scanned = true
	sc.walk(Claude, filepath.Join(opt.ClaudeDir, "projects"))
	sc.walk(Codex, filepath.Join(opt.CodexDir, "sessions"))
	sc.walk(Codex, filepath.Join(opt.CodexDir, "archived_sessions"))
	// Files that are gone keep their counted rows; their read state goes.
	live := map[string]bool{}
	for p, st := range ix.Files {
		if !sc.present[p] {
			delete(ix.Files, p)
		} else if st.Session != "" {
			live[st.Session] = true
		}
	}
	for k, v := range ix.Claude {
		if v[4] < sc.horizon {
			delete(ix.Claude, k)
		}
	}
	for k, v := range ix.Codex {
		// A session whose log is still indexed keeps its baseline, so a
		// session resumed after months adds only its new tokens.
		if v.At < sc.horizon && !live[k] {
			delete(ix.Codex, k)
		}
	}
	ix.UpdatedAt = now.UTC()
	if err := save(path, ix); err != nil {
		return ix, sc.stats, err
	}
	return ix, sc.stats, nil
}

func save(path string, ix *Index) error {
	sort.SliceStable(ix.Rows, func(a, b int) bool { return ix.Rows[a].Day < ix.Rows[b].Day })
	ix.rowIdx = nil
	data, err := json.Marshal(ix)
	if err != nil {
		return err
	}
	tmp, err := os.CreateTemp(filepath.Dir(path), ".index-*")
	if err != nil {
		return err
	}
	if _, err := tmp.Write(data); err != nil {
		tmp.Close()
		os.Remove(tmp.Name())
		return err
	}
	if err := tmp.Close(); err != nil {
		os.Remove(tmp.Name())
		return err
	}
	return os.Rename(tmp.Name(), path)
}

type scanner struct {
	ix      *Index
	opt     Options
	attr    *attributor
	horizon int64
	present map[string]bool
	stats   Stats
}

func (sc *scanner) errorf(format string, args ...any) {
	if len(sc.stats.Errors) < 20 {
		sc.stats.Errors = append(sc.stats.Errors, fmt.Sprintf(format, args...))
	}
}

func (sc *scanner) walk(provider, root string) {
	if _, err := os.Stat(root); err != nil {
		return
	}
	// WalkDir does not follow a symbolic link at the root (a log directory
	// moved to another disk and linked back).
	if r, err := filepath.EvalSymlinks(root); err == nil {
		root = r
	}
	_ = filepath.WalkDir(root, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			if p != root {
				sc.errorf("%s: %v", p, err)
			}
			return nil
		}
		if d.IsDir() || !strings.HasSuffix(d.Name(), ".jsonl") {
			return nil
		}
		info, err := d.Info()
		if err != nil {
			return nil
		}
		key := pathKey(p)
		sc.present[key] = true
		sc.stats.Files++
		sc.file(provider, key, p, info)
		return nil
	})
}

func headHash(f *os.File, size int64) string {
	n := size
	if n > 256 {
		n = 256
	}
	buf := make([]byte, n)
	if _, err := f.ReadAt(buf, 0); err != nil && !errors.Is(err, io.EOF) {
		return ""
	}
	sum := sha256.Sum256(buf)
	return hex.EncodeToString(sum[:8])
}

// pathKey is the index key of a log file: a hash, since log paths carry
// session IDs and encoded working directories.
func pathKey(p string) string {
	sum := sha256.Sum256([]byte(p))
	return hex.EncodeToString(sum[:12])
}

func (sc *scanner) file(provider, key, path string, info fs.FileInfo) {
	st := sc.ix.Files[key]
	size, mod := info.Size(), info.ModTime().UnixNano()
	if st != nil && st.Size == size && st.Mod == mod {
		return
	}
	f, err := os.Open(path)
	if err != nil {
		sc.errorf("%s: %v", path, err)
		return
	}
	defer f.Close()
	first := st == nil
	if st == nil {
		st = &fileState{}
		sc.ix.Files[key] = st
	}
	// The head is compared once at least 256 bytes exist, so a file that
	// was only a few bytes long at the last scan is not seen as replaced.
	head := headHash(f, size)
	if size < st.Offset || (st.Head != "" && st.Offset >= 256 && size >= 256 && head != st.Head) {
		// Truncated or replaced: read it again from the start. The
		// de-duplication state keeps lines counted before from counting
		// twice.
		*st = fileState{}
	}
	sc.stats.Changed++
	if _, err := f.Seek(st.Offset, io.SeekStart); err != nil {
		sc.errorf("%s: %v", path, err)
		return
	}
	r := bufio.NewReaderSize(f, 256<<10)
	off := st.Offset
	for {
		line, err := r.ReadSlice('\n')
		if errors.Is(err, bufio.ErrBufferFull) {
			// A very long line: read the rest of it, keeping at most
			// maxLine bytes to parse but counting every byte consumed.
			buf := append([]byte(nil), line...)
			consumed := int64(len(line))
			for errors.Is(err, bufio.ErrBufferFull) {
				line, err = r.ReadSlice('\n')
				consumed += int64(len(line))
				if len(buf) <= maxLine {
					buf = append(buf, line...)
				}
			}
			if err != nil {
				break // partial last line
			}
			off += consumed
			if len(buf) <= maxLine {
				sc.line(provider, st, buf, first)
			}
			continue
		}
		if err != nil {
			break // EOF; a partial last line is left for the next scan
		}
		off += int64(len(line))
		sc.line(provider, st, line, first)
	}
	sc.stats.Bytes += off - st.Offset
	st.Offset, st.Size, st.Mod = off, size, mod
	if off >= 256 || st.Head == "" {
		st.Head = head
	}
}

func (sc *scanner) line(provider string, st *fileState, line []byte, first bool) {
	switch provider {
	case Claude:
		sc.claudeLine(line, first)
	case Codex:
		sc.codexLine(st, line, first)
	}
}

func (sc *scanner) day(t time.Time) string { return t.In(sc.opt.Loc).Format("2006-01-02") }

// claudeLine counts an assistant message's usage. A message can appear on
// several lines (one per content block, again when a session is resumed
// or forked into another file) with the same message ID and request ID;
// output grows while it streams. Each of the four counts is taken at its
// largest over all lines, and only the growth over what was already
// counted is added.
func (sc *scanner) claudeLine(line []byte, first bool) {
	if !bytes.Contains(line, []byte(`"usage"`)) || !bytes.Contains(line, []byte(`"assistant"`)) {
		return
	}
	var m struct {
		Type      string    `json:"type"`
		Timestamp time.Time `json:"timestamp"`
		Cwd       string    `json:"cwd"`
		SessionID string    `json:"sessionId"`
		RequestID string    `json:"requestId"`
		Message   struct {
			ID    string               `json:"id"`
			Model string               `json:"model"`
			Usage *agents.ClaudeCounts `json:"usage"`
		} `json:"message"`
	}
	if json.Unmarshal(bytes.TrimSpace(line), &m) != nil || m.Type != "assistant" || m.Message.Usage == nil || m.Timestamp.IsZero() {
		return
	}
	u := *m.Message.Usage
	at := m.Timestamp.Unix()
	if m.Message.ID != "" || m.RequestID != "" {
		sum := sha256.Sum256([]byte(m.Message.ID + "\x00" + m.RequestID))
		key := hex.EncodeToString(sum[:8])
		prev, seen := sc.ix.Claude[key]
		if !seen && at < sc.horizon && !first {
			return
		}
		next := claudeSeen{max64(prev[0], u.Input), max64(prev[1], u.CacheWrite), max64(prev[2], u.CacheRead), max64(prev[3], u.Output), max64(prev[4], at)}
		u = agents.ClaudeCounts{Input: next[0] - prev[0], CacheWrite: next[1] - prev[1], CacheRead: next[2] - prev[2], Output: next[3] - prev[3]}
		sc.ix.Claude[key] = next
	}
	usage := u.Usage()
	if usage.IsZero() {
		return
	}
	model := m.Message.Model
	if model == "" {
		model = "unknown"
	}
	project, job := sc.attr.of(m.Cwd)
	row := Row{Day: sc.day(m.Timestamp), Provider: Claude, Model: model, Project: project, Job: job, Usage: usage}
	if job != "" {
		row.Session = agents.SessionHash(m.SessionID)
	}
	sc.ix.add(row)
}

// codexLine follows a rollout: session_meta and turn_context set the
// session, model and working directory; each token_count carries the
// session's cumulative total, and its growth over the largest total
// counted for the session is added on the line's day.
func (sc *scanner) codexLine(st *fileState, line []byte, first bool) {
	isMeta := bytes.Contains(line, []byte(`"session_meta"`))
	isTurn := bytes.Contains(line, []byte(`"turn_context"`))
	isCount := bytes.Contains(line, []byte(`"token_count"`))
	if !isMeta && !isTurn && !isCount {
		return
	}
	var ev struct {
		Timestamp time.Time `json:"timestamp"`
		Type      string    `json:"type"`
		Payload   struct {
			Type  string `json:"type"`
			ID    string `json:"id"`
			Cwd   string `json:"cwd"`
			Model string `json:"model"`
			Info  *struct {
				Total *agents.CodexCounts `json:"total_token_usage"`
			} `json:"info"`
		} `json:"payload"`
	}
	if json.Unmarshal(bytes.TrimSpace(line), &ev) != nil {
		return
	}
	p := ev.Payload
	switch {
	case ev.Type == "session_meta":
		if p.ID != "" {
			st.Session = agents.SessionHash(p.ID)
		}
		if p.Cwd != "" {
			st.Project, st.Job = sc.attr.of(p.Cwd)
		}
		if p.Model != "" {
			st.Model = p.Model
		}
	case ev.Type == "turn_context":
		if p.Model != "" {
			st.Model = p.Model
		}
		if p.Cwd != "" {
			st.Project, st.Job = sc.attr.of(p.Cwd)
		}
	case ev.Type == "event_msg" && p.Type == "token_count":
		if p.Info == nil || p.Info.Total == nil || ev.Timestamp.IsZero() {
			return
		}
		cur := *p.Info.Total
		key := st.Session
		if key == "" {
			return // no session_meta read: nothing to de-duplicate against
		}
		at := ev.Timestamp.Unix()
		seen := sc.ix.Codex[key]
		if seen == nil {
			if at < sc.horizon && !first {
				return
			}
			seen = &codexSeen{}
			sc.ix.Codex[key] = seen
		}
		prev := seen.Last
		next := agents.CodexCounts{Input: max64(prev.Input, cur.Input), Cached: max64(prev.Cached, cur.Cached), CacheWrite: max64(prev.CacheWrite, cur.CacheWrite),
			Output: max64(prev.Output, cur.Output), Reasoning: max64(prev.Reasoning, cur.Reasoning)}
		delta, _ := next.Minus(prev)
		seen.Last, seen.At = next, max64(seen.At, at)
		usage := delta.Usage()
		if usage.IsZero() {
			return
		}
		model := st.Model
		if model == "" {
			model = "unknown"
		}
		project := st.Project
		if project == "" {
			project = "unknown"
		}
		row := Row{Day: sc.day(ev.Timestamp), Provider: Codex, Model: model, Project: project, Job: st.Job, Usage: usage}
		if st.Job != "" {
			row.Session = st.Session
		}
		sc.ix.add(row)
	}
}

func max64(a, b int64) int64 {
	if a > b {
		return a
	}
	return b
}

// attributor maps a working directory to a project name and, inside a job
// worktree, the job.
type attributor struct {
	jobs  []jobPath
	cache map[string][2]string
}

type jobPath struct{ dir, id, project string }

func newAttributor(jobs []state.Job) *attributor {
	a := &attributor{cache: map[string][2]string{}}
	for _, j := range jobs {
		if j.Worktree == "" {
			continue
		}
		project := j.Upstream
		if project == "" {
			project = j.Repo
		}
		for _, d := range pathForms(j.Worktree) {
			a.jobs = append(a.jobs, jobPath{dir: d, id: j.ID, project: project})
		}
	}
	return a
}

// pathForms is a path as written and with symbolic links resolved.
func pathForms(p string) []string {
	p = filepath.Clean(p)
	out := []string{p}
	if r, err := filepath.EvalSymlinks(p); err == nil && r != p {
		out = append(out, r)
	}
	return out
}

func within(p, dir string) bool {
	return p == dir || strings.HasPrefix(p, dir+string(filepath.Separator))
}

func (a *attributor) of(cwd string) (project, job string) {
	if cwd == "" {
		return "unknown", ""
	}
	if v, ok := a.cache[cwd]; ok {
		return v[0], v[1]
	}
	project = ProjectName(cwd)
	clean := filepath.Clean(cwd)
	for _, jp := range a.jobs {
		if within(clean, jp.dir) {
			project, job = jp.project, jp.id
			break
		}
	}
	a.cache[cwd] = [2]string{project, job}
	return project, job
}

// ProjectName names the project of a working directory: the base name of
// the nearest enclosing directory that has a .git entry (a repository or a
// worktree), else the directory's own base name. Only file names are
// looked at; nothing is run.
func ProjectName(cwd string) string {
	clean := filepath.Clean(cwd)
	home, _ := os.UserHomeDir()
	for d := clean; ; {
		if home != "" && d == filepath.Clean(home) {
			break
		}
		if _, err := os.Lstat(filepath.Join(d, ".git")); err == nil {
			return filepath.Base(d)
		}
		parent := filepath.Dir(d)
		if parent == d {
			break
		}
		d = parent
	}
	if home != "" && clean == filepath.Clean(home) {
		return "~"
	}
	return filepath.Base(clean)
}
