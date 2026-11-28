// Command gh-assistant is Assistant for GitHub, an on-call agent for your
// GitHub repos. It runs as a GitHub CLI extension: `gh assistant <command>`.
//
// Phase 1 provides read-only commands only; nothing writes to GitHub.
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

	"github.com/yintamaa/gh-assistant/internal/config"
	"github.com/yintamaa/gh-assistant/internal/ghx"
)

// runner is the gh/git runner; nil runs real processes. Tests replace it.
var runner ghx.Runner

// version is set at build time with -ldflags "-X main.version=...".
var version = "dev"

const usage = `Assistant for GitHub - an on-call agent for your GitHub repos (phase 1: read-only)

Usage:
  gh assistant [--config FILE] <command> [flags]

Commands:
  agents                         detect agent CLIs, list live model catalogs, resolve role pools
  bind <owner/repo> [--write]    draft a repo profile from the upstream's own docs (prints; --write saves it)
  scan [--repo ID] [--json]      list candidate issues with exclusion reasons
       [--mark-seen] [--limit N]
  status [--json]                list jobs in $GH_ASSISTANT_HOME/jobs
  run <repo>#<issue> --dry-run   print the job plan (non-dry-run is not implemented in phase 1)
  version                        print the version

Environment:
  GH_ASSISTANT_HOME   data directory (default ~/.gh-assistant); config defaults to $GH_ASSISTANT_HOME/config.json

Phase 1 never writes to GitHub: no comments, pushes, forks or pull requests.
`

type app struct {
	stdout, stderr io.Writer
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
	a := &app{stdout: stdout, stderr: stderr, home: config.Home(), client: ghx.NewClient(runner)}
	global := flag.NewFlagSet("gh-assistant", flag.ContinueOnError)
	global.SetOutput(stderr)
	global.StringVar(&a.configPath, "config", "", "config file (default $GH_ASSISTANT_HOME/config.json)")
	global.Usage = func() { fmt.Fprint(stdout, usage) }
	if err := global.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return 0
		}
		return 2
	}
	rest := global.Args()
	if len(rest) == 0 {
		fmt.Fprint(stderr, usage)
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
	case "version":
		fmt.Fprintln(stdout, "gh-assistant", version)
		return 0
	case "help":
		fmt.Fprint(stdout, usage)
		return 0
	default:
		fmt.Fprintf(stderr, "unknown command %q\n\n%s", cmd, usage)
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

func firstNonEmpty(values ...string) string {
	for _, v := range values {
		if v != "" {
			return v
		}
	}
	return ""
}
