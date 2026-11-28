// Package bind drafts a repository profile from what the upstream publishes:
// contributing guides, agent instructions, PR template, CODEOWNERS, build
// manifests and recent commit subjects. It only reads; creating a fork or
// saving the profile is left to the caller.
package bind

import (
	"context"
	"errors"
	"fmt"
	"os"
	"regexp"
	"strconv"
	"strings"
	"unicode"

	"github.com/yintamaa/gh-assistant/internal/ghx"
	"github.com/yintamaa/gh-assistant/internal/profiles"
)

// Reader is the read-only GitHub surface bind needs.
type Reader interface {
	GetRepo(ctx context.Context, fullName string) (ghx.Repo, error)
	ListDir(ctx context.Context, fullName, path, ref string) ([]ghx.Entry, error)
	ReadFile(ctx context.Context, fullName, path, ref string) (string, error)
	RecentCommitSubjects(ctx context.Context, fullName, ref string, n int) ([]string, error)
}

// Fork describes the viewer's fork.
type Fork struct {
	Exists   bool   `json:"exists"`
	FullName string `json:"fullName,omitempty"`
	URL      string `json:"url,omitempty"`
	// Command is what would create the fork; it is printed, never run here.
	Command string `json:"command,omitempty"`
}

// Draft is a proposed profile and the evidence behind each choice.
type Draft struct {
	Profile        profiles.Profile `json:"profile"`
	Evidence       []string         `json:"evidence"`
	Sources        []string         `json:"sources"`
	Fork           Fork             `json:"fork"`
	Checkout       string           `json:"checkout"`
	CheckoutExists bool             `json:"checkoutExists"`
	Warnings       []string         `json:"warnings,omitempty"`
}

// Options tune Bind.
type Options struct {
	ID      string // profile ID; default derived from the repo name
	Login   string // viewer login, used to look for a fork
	Workdir string // to report the default checkout location
}

func findEntry(entries []ghx.Entry, typ string, names ...string) string {
	for _, want := range names {
		for _, e := range entries {
			if e.Type == typ && strings.EqualFold(e.Name, want) {
				return e.Path
			}
		}
	}
	return ""
}

// Bind reads the upstream and drafts a profile.
func Bind(ctx context.Context, r Reader, upstream string, opt Options) (*Draft, error) {
	if !profiles.ValidUpstream(upstream) {
		return nil, fmt.Errorf("%q must be owner/repo", upstream)
	}
	repo, err := r.GetRepo(ctx, upstream)
	if err != nil {
		return nil, fmt.Errorf("read %s: %w", upstream, err)
	}
	if repo.FullName != "" {
		upstream = repo.FullName
	}
	id := opt.ID
	if id == "" {
		id = profiles.IDFor(upstream)
	}
	d := &Draft{Profile: profiles.Defaults(id, upstream)}
	p := &d.Profile
	branch := repo.DefaultBranch
	if branch != "" {
		p.DefaultBranch = branch
		d.Evidence = append(d.Evidence, "defaultBranch="+branch+": repository settings")
	}
	if repo.Archived {
		d.Warnings = append(d.Warnings, "repository is archived")
	}
	if repo.Fork && repo.Parent != nil {
		d.Warnings = append(d.Warnings, fmt.Sprintf("%s is itself a fork of %s; you may want to bind the parent", upstream, repo.Parent.FullName))
	}

	root, err := r.ListDir(ctx, upstream, "", branch)
	if err != nil {
		return nil, fmt.Errorf("list %s: %w", upstream, err)
	}
	var dotGitHub, docs []ghx.Entry
	if findEntry(root, "dir", ".github") != "" {
		if dotGitHub, err = r.ListDir(ctx, upstream, ".github", branch); err != nil {
			return nil, err
		}
	}
	if findEntry(root, "dir", "docs") != "" {
		if docs, err = r.ListDir(ctx, upstream, "docs", branch); err != nil {
			return nil, err
		}
	}
	read := func(path string) string {
		if path == "" {
			return ""
		}
		text, err := r.ReadFile(ctx, upstream, path, branch)
		if err != nil {
			d.Warnings = append(d.Warnings, "could not read "+path+": "+err.Error())
			return ""
		}
		d.Sources = append(d.Sources, path)
		return text
	}
	first := func(paths ...string) string {
		for _, p := range paths {
			if p != "" {
				return p
			}
		}
		return ""
	}
	contribNames := []string{"CONTRIBUTING.md", "CONTRIBUTING", "CONTRIBUTING.rst", "CONTRIBUTING.txt"}
	contributing := first(findEntry(dotGitHub, "file", contribNames...), findEntry(root, "file", contribNames...), findEntry(docs, "file", contribNames...))
	var guide strings.Builder
	guide.WriteString(read(contributing))
	for _, name := range []string{"AGENTS.md", "CLAUDE.md"} {
		guide.WriteString("\n")
		guide.WriteString(read(findEntry(root, "file", name)))
	}
	docText := guide.String()

	tmplNames := []string{"pull_request_template.md", "PULL_REQUEST_TEMPLATE.md"}
	if tmpl := first(findEntry(dotGitHub, "file", tmplNames...), findEntry(root, "file", tmplNames...), findEntry(docs, "file", tmplNames...)); tmpl != "" {
		p.PRTemplate = tmpl
		d.Evidence = append(d.Evidence, "prTemplate="+tmpl+": file exists")
	} else if findEntry(dotGitHub, "dir", "PULL_REQUEST_TEMPLATE") != "" {
		d.Evidence = append(d.Evidence, "prTemplate: .github/PULL_REQUEST_TEMPLATE/ has several templates; pick one by hand")
	}
	if owners := first(findEntry(dotGitHub, "file", "CODEOWNERS"), findEntry(root, "file", "CODEOWNERS"), findEntry(docs, "file", "CODEOWNERS")); owners != "" {
		rules := 0
		for _, line := range strings.Split(read(owners), "\n") {
			if line = strings.TrimSpace(line); line != "" && !strings.HasPrefix(line, "#") {
				rules++
			}
		}
		d.Evidence = append(d.Evidence, fmt.Sprintf("CODEOWNERS: %s has %d rule(s); owners' review may be required", owners, rules))
	}

	claim, ev := InferClaim(docText)
	p.Claim = claim
	d.Evidence = append(d.Evidence, ev...)
	update, force, ev := InferUpdate(docText)
	p.Update, p.ForcePush = update, force
	d.Evidence = append(d.Evidence, ev...)

	subjects, err := r.RecentCommitSubjects(ctx, upstream, branch, 30)
	if err != nil {
		d.Warnings = append(d.Warnings, "could not read recent commits: "+err.Error())
	}
	commit, ev := InferCommit(docText, subjects)
	p.Commit = commit
	d.Evidence = append(d.Evidence, ev...)

	readme := read(findEntry(root, "file", "README.md", "README"))
	lang, ev := InferLanguage(subjects, docText+"\n"+readme)
	p.Language = lang
	d.Evidence = append(d.Evidence, ev...)

	manifests := map[string]string{}
	for _, name := range []string{"Makefile", "package.json", "go.mod", "Cargo.toml", "pyproject.toml"} {
		if path := findEntry(root, "file", name); path != "" {
			manifests[name] = ""
			if name == "Makefile" || name == "package.json" {
				manifests[name] = read(path)
			}
		}
	}
	for _, lock := range []string{"bun.lock", "bun.lockb", "pnpm-lock.yaml", "yarn.lock"} {
		if findEntry(root, "file", lock) != "" {
			manifests[lock] = ""
		}
	}
	verify, ev := InferVerify(docText, manifests)
	p.Verify = verify
	d.Evidence = append(d.Evidence, ev...)

	if opt.Login != "" {
		forkName := opt.Login + "/" + p.Name()
		fork, err := r.GetRepo(ctx, forkName)
		switch {
		case err == nil && fork.Fork && fork.Parent != nil && strings.EqualFold(fork.Parent.FullName, upstream):
			d.Fork = Fork{Exists: true, FullName: fork.FullName, URL: fork.SSHURL}
			p.Fork = fork.SSHURL
		case err == nil:
			d.Warnings = append(d.Warnings, forkName+" exists but is not a fork of "+upstream+"; set profile.fork by hand")
		case errors.Is(err, ghx.ErrNotFound):
			d.Fork = Fork{Command: "gh repo fork " + upstream + " --clone=false --remote=false"}
		default:
			d.Warnings = append(d.Warnings, "could not check for a fork: "+err.Error())
		}
	} else {
		d.Warnings = append(d.Warnings, "viewer login unknown; fork not checked")
	}
	if repo.Permissions != nil && repo.Permissions.Push {
		d.Evidence = append(d.Evidence, "you have push access to "+upstream+"; own-repo layers (merge gate, CI on-call) will apply once implemented")
	}

	d.Checkout = p.CheckoutDir(opt.Workdir)
	if d.Checkout != "" {
		if _, err := os.Stat(d.Checkout); err == nil {
			d.CheckoutExists = true
		}
	}
	if err := p.Validate(); err != nil {
		return nil, fmt.Errorf("drafted profile is invalid: %w", err)
	}
	return d, nil
}

var (
	claimFieldRe  = regexp.MustCompile("(?:^|[\\s`'\"(>*])(Claim|Plan|ETA|Acceptance|Agent):")
	claimAskRe    = regexp.MustCompile(`(?i)\bclaim (it|the issue|an issue|issues)\b|comment starting\W+claim:`)
	optionalAskRe = regexp.MustCompile(`(?i)(leave a comment|comment on the issue|let (us|the maintainers) know)[^.\n]{0,80}(working on|pick(ing)? (it|this) up|take|claim)|ask to be assigned|assign (it|the issue|yourself)`)
	hoursRe       = regexp.MustCompile(`(?i)(\d{1,3})\s*hours?`)
	agentYesRe    = regexp.MustCompile("Agent: yes")
)

// sentences splits text roughly into sentences for local keyword checks.
func sentences(text string) []string {
	return regexp.MustCompile(`[.;\n]\s`).Split(text, -1)
}

// InferClaim reads the claim protocol from contributing docs. Without an
// explicit protocol it returns ClaimNone: posting claim comments on a repo
// that did not ask for them is noise.
func InferClaim(text string) (profiles.Claim, []string) {
	claim := profiles.Claim{Mode: profiles.ClaimNone, Template: profiles.DefaultClaimTemplate}
	fields := map[string]bool{}
	for _, m := range claimFieldRe.FindAllStringSubmatch(text, -1) {
		fields[m[1]] = true
	}
	var ev []string
	switch {
	case fields["Claim"] && (claimAskRe.MatchString(text) || fields["Plan"]):
		claim.Mode = profiles.ClaimComment
		lines := []string{"Claim: {{.Summary}}"}
		if fields["Plan"] {
			lines = append(lines, "Plan: {{.Plan}}")
		}
		if fields["ETA"] {
			lines = append(lines, "ETA: {{.ETA}}")
		}
		if fields["Agent"] {
			if agentYesRe.MatchString(text) {
				lines = append(lines, "Agent: yes ({{.Machine}} / {{.Branch}})")
			} else {
				lines = append(lines, "Agent: {{.Agent}}")
			}
		}
		claim.Template = strings.Join(lines, "\n")
		var names []string
		for _, f := range []string{"Claim", "Plan", "ETA", "Agent", "Acceptance"} {
			if fields[f] {
				names = append(names, f+":")
			}
		}
		ev = append(ev, "claim.mode=comment: guide asks for a claim comment with "+strings.Join(names, " "))
		if fields["Acceptance"] {
			ev = append(ev, "claim: guide also asks for Acceptance: on some changes; the triage agent must add it when it applies")
		}
		for _, s := range sentences(text) {
			ls := strings.ToLower(s)
			if !strings.Contains(ls, "take over") && !strings.Contains(ls, "claim") && !strings.Contains(ls, "stale") {
				continue
			}
			if m := hoursRe.FindStringSubmatch(s); m != nil {
				n, _ := strconv.Atoi(m[1])
				if n >= 2 {
					claim.StaleTakeoverHours = n
					claim.RenewHours = n - max(1, n/6)
					ev = append(ev, fmt.Sprintf("claim.staleTakeoverHours=%d, renewHours=%d: claims go stale after %d hours without an update", n, claim.RenewHours, n))
					break
				}
			}
		}
	case optionalAskRe.MatchString(text):
		claim.Mode = profiles.ClaimOptional
		ev = append(ev, "claim.mode=optional: guide asks contributors to say they are working on an issue")
	default:
		ev = append(ev, "claim.mode=none: no claim protocol found (safe default: no comment)")
	}
	return claim, ev
}

var (
	noForceRe      = regexp.MustCompile(`(?i)\b(never|do not|don't|no|avoid)\s+force[- ]?push`)
	forceOKRe      = regexp.MustCompile(`(?i)force[- ]?push(ing)?\s+(is|are)\s+(fine|ok|okay|allowed|welcome)`)
	preferMergeRe  = regexp.MustCompile("(?i)merg(e|ing)\\s+`?(origin/|upstream/)?(main|master|the (base|default|target) branch)`?|preferred over a rebase|(do not|don't|never) rebase")
	preferRebaseRe = regexp.MustCompile(`(?i)\b(please|always)\s+rebase|rebase\s+(your branch\s+)?(on|onto)\s+(the latest\s+)?(origin/|upstream/)?(main|master)`)
)

// InferUpdate decides how a branch is brought up to date. Merging the base
// branch without force-pushing is the default; rebasing is chosen only when
// the guide asks for it and does not forbid force-pushing.
func InferUpdate(text string) (update string, forcePush bool, ev []string) {
	update = "merge"
	noForce := noForceRe.MatchString(text)
	switch {
	case noForce:
		ev = append(ev, "forcePush=false: guide forbids force-pushing")
	case forceOKRe.MatchString(text):
		forcePush = true
		ev = append(ev, "forcePush=true: guide allows force-pushing")
	}
	switch {
	case preferMergeRe.MatchString(text):
		ev = append(ev, "update=merge: guide asks to merge the base branch")
	case preferRebaseRe.MatchString(text) && !noForce:
		update, forcePush = "rebase", true
		ev = append(ev, "update=rebase, forcePush=true: guide asks to rebase")
	default:
		ev = append(ev, "update=merge: no policy found (safe default: merge, never force-push)")
	}
	return update, forcePush, ev
}

var (
	conventionalRe   = regexp.MustCompile(`^[a-z]+(\([^)]+\))?!?: \S`)
	conventionalDoc  = regexp.MustCompile(`(?i)conventional commits?|conventionalcommits\.org`)
	descriptionAfter = regexp.MustCompile(`^[a-z]+(\([^)]+\))?!?: `)
)

// hanRatio is the share of Han characters among letters.
func hanRatio(text string) float64 {
	han, letters := 0, 0
	for _, r := range text {
		switch {
		case unicode.Is(unicode.Han, r):
			han++
			letters++
		case unicode.IsLetter(r):
			letters++
		}
	}
	if letters == 0 {
		return 0
	}
	return float64(han) / float64(letters)
}

// InferCommit picks the commit style from the guide or recent history.
func InferCommit(text string, subjects []string) (string, []string) {
	conv, zh := 0, 0
	for _, s := range subjects {
		if conventionalRe.MatchString(s) {
			conv++
			if hanRatio(descriptionAfter.ReplaceAllString(s, "")) > 0.3 {
				zh++
			}
		}
	}
	switch {
	case len(subjects) > 0 && conv*10 >= len(subjects)*6:
		ev := fmt.Sprintf("commit: %d of %d recent subjects are type(scope): ...", conv, len(subjects))
		if zh*2 > conv {
			return "type(scope): description written in Chinese", []string{ev + ", most descriptions in Chinese"}
		}
		return "conventional", []string{ev}
	case conventionalDoc.MatchString(text):
		return "conventional", []string{"commit=conventional: guide mentions Conventional Commits"}
	case len(subjects) > 0:
		return "free-form", []string{fmt.Sprintf("commit=free-form: only %d of %d recent subjects are conventional; match the history", conv, len(subjects))}
	default:
		return "conventional", []string{"commit=conventional: no history read (default)"}
	}
}

// InferLanguage picks en or zh from commit subjects, falling back to docs.
func InferLanguage(subjects []string, docs string) (string, []string) {
	source, text := "recent commit subjects", strings.Join(subjects, "\n")
	if strings.TrimSpace(text) == "" {
		source, text = "README and guides", docs
	}
	if r := hanRatio(text); r > 0.3 {
		return "zh", []string{fmt.Sprintf("language=zh: %.0f%% of letters in %s are Chinese", r*100, source)}
	}
	return "en", []string{"language=en: " + source + " are mostly English"}
}

var (
	fenceRe     = regexp.MustCompile("(?s)```[a-zA-Z]*\n(.*?)```")
	inlineRe    = regexp.MustCompile("`([^`\n]{3,160})`")
	verifyCmdRe = regexp.MustCompile(`^(cd [\w./-]+ && )?([A-Z_]+=\S+ )*(` +
		`make (test|check|lint|build|verify)\b[^|;]*` +
		`|go (build|test|vet) [\w./-]+` +
		`|(npm|pnpm|yarn|bun) (run )?(build|test|lint|typecheck|check)` +
		`|cargo (build|test|clippy)\b[^|;]*` +
		`|(python3? -m )?pytest\b[^|;]*` +
		`|(python3?|node|bun|sh|bash) [\w./-]*scripts/[\w./-]*(check|test|lint|verify)[\w./-]*(\s+[\w./=:-]+)*` +
		`|(\./)?[\w./-]*scripts/[\w./-]*(check|test|lint|verify)[\w-]*\.sh(\s+[\w./=:-]+)*` +
		`|[\w./-]*scripts/ci/[\w-]+\.sh` +
		`)$`)
)

// commandLines extracts candidate commands from fenced blocks and inline
// code in the guides.
func commandLines(text string) []string {
	var out []string
	for _, m := range fenceRe.FindAllStringSubmatch(text, -1) {
		out = append(out, strings.Split(m[1], "\n")...)
	}
	for _, m := range inlineRe.FindAllStringSubmatch(text, -1) {
		out = append(out, m[1])
	}
	return out
}

func cleanCommand(line string) string {
	line = strings.TrimSpace(line)
	line = strings.TrimPrefix(line, "$ ")
	if i := strings.Index(line, " #"); i >= 0 {
		line = line[:i]
	}
	return strings.TrimSpace(line)
}

const maxVerify = 6

// InferVerify proposes verify commands: commands from the guides first,
// then ones implied by build manifests (Makefile targets, package.json
// scripts, go.mod, Cargo.toml).
func InferVerify(text string, manifests map[string]string) ([]string, []string) {
	var cmds, ev []string
	seen := map[string]bool{}
	add := func(cmd, why string) {
		if seen[cmd] || len(cmds) >= maxVerify {
			return
		}
		seen[cmd] = true
		cmds = append(cmds, cmd)
		ev = append(ev, "verify: "+cmd+" ("+why+")")
	}
	for _, line := range commandLines(text) {
		cmd := cleanCommand(line)
		if cmd == "" || strings.ContainsAny(cmd, "<>") {
			continue
		}
		for _, part := range strings.Split(cmd, " && ") {
			if verifyCmdRe.MatchString(part) || verifyCmdRe.MatchString(cmd) {
				add(cmd, "from the guide")
				break
			}
		}
	}
	if len(cmds) > 0 {
		return cmds, ev
	}
	if mk, ok := manifests["Makefile"]; ok {
		for _, target := range []string{"test", "check", "lint"} {
			if regexp.MustCompile(`(?m)^` + target + `\s*:`).MatchString(mk) {
				add("make "+target, "Makefile target")
			}
		}
	}
	if pkg, ok := manifests["package.json"]; ok {
		runner := "npm"
		switch {
		case hasKey(manifests, "bun.lock", "bun.lockb"):
			runner = "bun"
		case hasKey(manifests, "pnpm-lock.yaml"):
			runner = "pnpm"
		case hasKey(manifests, "yarn.lock"):
			runner = "yarn"
		}
		for _, script := range []string{"build", "test", "lint", "typecheck"} {
			if regexp.MustCompile(`"` + script + `"\s*:`).MatchString(pkg) {
				add(runner+" run "+script, "package.json script")
			}
		}
	}
	if hasKey(manifests, "go.mod") {
		add("go build ./...", "go.mod")
		add("go test ./...", "go.mod")
	}
	if hasKey(manifests, "Cargo.toml") {
		add("cargo test", "Cargo.toml")
	}
	if len(cmds) == 0 {
		ev = append(ev, "verify: nothing found; add the repository's checks by hand")
	}
	return cmds, ev
}

func hasKey(m map[string]string, keys ...string) bool {
	for _, k := range keys {
		if _, ok := m[k]; ok {
			return true
		}
	}
	return false
}
