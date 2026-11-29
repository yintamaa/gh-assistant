// Command gh-assistant is Assistant for GitHub, an on-call agent for your
// GitHub repos. It runs as a GitHub CLI extension: `gh assistant <command>`.
//
// GitHub writes happen only in run, babysit, abandon and watch, behind
// per-stage gates and the intent/read-back ledger in internal/pipeline.
package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"os/signal"
	"time"

	"github.com/yintamaa/gh-assistant/internal/config"
	"github.com/yintamaa/gh-assistant/internal/ghx"
)

// runner is the gh/git runner; nil runs real processes. Tests replace it.
var runner ghx.Runner

// version is set at build time with -ldflags "-X main.version=...".
var version = "dev"

const usageText = `Assistant for GitHub - an on-call agent for your GitHub repos

Usage:
  gh assistant [--config FILE] <command> [flags]

Commands:
  agents                         detect agent CLIs, list live model catalogs, resolve role pools
  bind <owner/repo> [--write]    draft a repo profile from the upstream's own docs (prints; --write saves it)
  scan [--repo ID] [--json]      list candidate issues with exclusion reasons
       [--mark-seen] [--limit N]
  status [--json]                list jobs in $GH_ASSISTANT_HOME/jobs
  run <owner/repo>#<issue>       drive the contribution pipeline for one issue
      [--dry-run] [--yes] [--until STAGE]
                                 stages: triage, claim, worktree, implement, review, submit, babysit, done
  babysit [<repo>#<issue>]       one pass over open PRs: conflicts, failing checks, review comments
  abandon <repo>#<issue> --reason TEXT
                                 post "Abandon:" on a live claim and stop the job
  watch [--once]                 scan for new issues and babysit open jobs until interrupted
  usage [--days 7|30] [--json]    token usage of every local Claude Code and Codex session, and budgets
        [--by day|model|project|provider|job] [--scope all|own]
  serve [--addr 127.0.0.1:7777]  local web console: board, approvals, job details, repos, agents
        [--open]
  version                        print the version

Environment:
  GH_ASSISTANT_HOME   data directory (default ~/.gh-assistant); config defaults to $GH_ASSISTANT_HOME/config.json
  CLAUDE_CONFIG_DIR   Claude Code's directory, read by usage (default ~/.claude)
  CODEX_HOME          Codex's directory, read by usage (default ~/.codex)

GitHub writes (claim and other comments, pushes to your fork, pull requests) happen only in
run/babysit/abandon/watch, behind per-stage gates; claim and submit ask for confirmation by
default. Every write is recorded before it is made and read back before it counts.
`

type app struct {
	stdout, stderr io.Writer
	stdin          io.Reader
	ctx            context.Context
	interactive    bool
	readbackDelay  time.Duration
	catalogTimeout time.Duration
	configPath     string
	home           string
	client         *ghx.Client

	identityDone bool
	ident        identity
}

func main() {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt)
	defer stop()
	os.Exit(run(ctx, os.Args[1:], os.Stdout, os.Stderr))
}

func run(ctx context.Context, args []string, stdout, stderr io.Writer) int {
	a := &app{ctx: ctx, stdout: stdout, stderr: stderr, stdin: os.Stdin, interactive: interactiveStdin(), readbackDelay: 2 * time.Second,
		home: config.Home(), client: ghx.NewClient(runner)}
	global := flag.NewFlagSet("gh-assistant", flag.ContinueOnError)
	global.SetOutput(stderr)
	global.StringVar(&a.configPath, "config", "", "config file (default $GH_ASSISTANT_HOME/config.json)")
	global.Usage = func() { fmt.Fprint(stdout, usageText) }
	if err := global.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return 0
		}
		return 2
	}
	rest := global.Args()
	if len(rest) == 0 {
		fmt.Fprint(stderr, usageText)
		return 2
	}
	cmd, rest := rest[0], rest[1:]
	var err error
	switch cmd {
	case "agents":
		err = a.agents(ctx, rest)
	case "bind":
		err = a.bind(ctx, rest)
	case "scan":
		err = a.scan(ctx, rest)
	case "status":
		err = a.status(rest)
	case "run":
		err = a.run(ctx, rest)
	case "babysit":
		err = a.babysit(ctx, rest)
	case "abandon":
		err = a.abandon(ctx, rest)
	case "watch":
		err = a.watch(ctx, rest)
	case "usage":
		err = a.usage(rest)
	case "serve":
		err = a.serve(ctx, rest)
	case "version":
		fmt.Fprintln(stdout, "gh-assistant", version)
		return 0
	case "help":
		fmt.Fprint(stdout, usageText)
		return 0
	default:
		fmt.Fprintf(stderr, "unknown command %q\n\n%s", cmd, usageText)
		return 2
	}
	if errors.Is(err, flag.ErrHelp) {
		return 0
	}
	var ue usageError
	if errors.As(err, &ue) {
		fmt.Fprintln(stderr, "gh-assistant:", err)
		return 2
	}
	if err != nil {
		fmt.Fprintln(stderr, "gh-assistant:", err)
		return 1
	}
	return 0
}

type usageError struct{ msg string }

func (e usageError) Error() string { return e.msg }

// newFlags creates a subcommand flag set that also accepts --config.
func (a *app) newFlags(name string) *flag.FlagSet {
	fs := flag.NewFlagSet(name, flag.ContinueOnError)
	fs.SetOutput(a.stderr)
	fs.StringVar(&a.configPath, "config", a.configPath, "config file")
	return fs
}

// parseInterspersed lets flags follow positional arguments.
func parseInterspersed(fs *flag.FlagSet, args []string) ([]string, error) {
	var positional []string
	for {
		if err := fs.Parse(args); err != nil {
			return nil, err
		}
		args = fs.Args()
		if len(args) == 0 {
			return positional, nil
		}
		positional = append(positional, args[0])
		args = args[1:]
	}
}

func (a *app) configFile() string {
	if a.configPath != "" {
		return a.configPath
	}
	return config.DefaultPath()
}

func (a *app) loadConfig() (*config.Loaded, error) {
	l, err := config.Load(a.configFile())
	if err != nil {
		return nil, err
	}
	for _, w := range l.Warnings {
		fmt.Fprintln(a.stderr, "warning:", w)
	}
	return l, nil
}

func (a *app) printJSON(v any) error {
	enc := json.NewEncoder(a.stdout)
	enc.SetIndent("", "  ")
	return enc.Encode(v)
}

// identity is who commits and comments are attributed to.
type identity struct {
	Login string `json:"login,omitempty"`
	Name  string `json:"name,omitempty"`
	Email string `json:"email,omitempty"`
}

func (i identity) author() string {
	if i.Name == "" && i.Email == "" {
		return ""
	}
	return fmt.Sprintf("%s <%s>", i.Name, i.Email)
}

// identity resolves the identity once: config overrides first, then
// `git config user.name/email`, then `gh api user` (login, and the noreply
// address as the email fallback; skipped when offline). Lookups are
// read-only.
func (a *app) identity(ctx context.Context, cfg *config.Loaded, online bool) identity {
	if a.identityDone {
		return a.ident
	}
	a.identityDone = true
	id := identity{}
	if cfg != nil {
		id = identity{Login: cfg.Config.Identity.GitHub, Name: cfg.Config.Identity.Name, Email: cfg.Config.Identity.Email}
	}
	if id.Name == "" {
		id.Name = a.client.GitConfig(ctx, "user.name")
	}
	if id.Email == "" {
		id.Email = a.client.GitConfig(ctx, "user.email")
	}
	if online && (id.Login == "" || id.Name == "" || id.Email == "") {
		viewer, err := a.client.Viewer(ctx)
		if err != nil {
			fmt.Fprintln(a.stderr, "warning: could not read the GitHub user (gh auth status?):", err)
		} else {
			if id.Login == "" {
				id.Login = viewer.Login
			}
			if id.Name == "" {
				id.Name = firstNonEmpty(viewer.Name, viewer.Login)
			}
			if id.Email == "" {
				id.Email = viewer.NoreplyEmail()
			}
		}
	}
	a.ident = id
	return id
}

// interactiveStdin reports whether stdin is a terminal. Tests replace it.
var interactiveStdin = func() bool {
	fi, err := os.Stdin.Stat()
	return err == nil && fi.Mode()&os.ModeCharDevice != 0
}

func firstNonEmpty(values ...string) string {
	for _, v := range values {
		if v != "" {
			return v
		}
	}
	return ""
}
