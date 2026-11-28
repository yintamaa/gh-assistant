// Package ghx is a thin runner for the gh and git CLIs. Every invocation goes
// through an allowlist (see Policy): by default anything that could write to GitHub
// (comments, pushes, PRs, REST writes, GraphQL mutations) is refused before a
// process is started.
package ghx

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os/exec"
	"regexp"
	"strings"
	"time"
)

// ErrWriteRefused is returned for any command the read-only guard rejects.
var ErrWriteRefused = errors.New("refused by the gh-assistant command allowlist")

// Runner runs one external command and returns stdout. Tests inject fakes.
type Runner interface {
	Run(ctx context.Context, dir, name string, args ...string) ([]byte, error)
}

// ExecRunner runs real processes.
type ExecRunner struct {
	Timeout time.Duration
}

// Run implements Runner. stderr is folded into the error.
func (r ExecRunner) Run(ctx context.Context, dir, name string, args ...string) ([]byte, error) {
	timeout := r.Timeout
	if timeout <= 0 {
		timeout = 60 * time.Second
	}
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	cmd := exec.CommandContext(ctx, name, args...)
	cmd.Dir = dir
	cmd.WaitDelay = 2 * time.Second
	var stdout, stderr bytes.Buffer
	cmd.Stdout, cmd.Stderr = &stdout, &stderr
	if err := cmd.Run(); err != nil {
		msg := strings.TrimSpace(stderr.String())
		if len(msg) > 2000 {
			msg = msg[:2000] + "…"
		}
		if msg != "" {
			return stdout.Bytes(), fmt.Errorf("%s %s: %w: %s", name, firstArgs(args), err, msg)
		}
		return stdout.Bytes(), fmt.Errorf("%s %s: %w", name, firstArgs(args), err)
	}
	return stdout.Bytes(), nil
}

func firstArgs(args []string) string {
	if len(args) > 2 {
		args = args[:2]
	}
	return strings.Join(args, " ")
}

// ReadOnly wraps a Runner and refuses write-capable commands.
type ReadOnly struct {
	Next Runner
}

// Run implements Runner.
func (r ReadOnly) Run(ctx context.Context, dir, name string, args ...string) ([]byte, error) {
	if err := CheckReadOnly(name, args); err != nil {
		return nil, err
	}
	return r.Next.Run(ctx, dir, name, args...)
}

var mutationRe = regexp.MustCompile(`(?i)\bmutation\b`)

// git subcommands that never touch a remote's state.
var gitReadOnly = map[string]bool{"rev-parse": true, "log": true, "status": true, "show": true, "diff": true, "ls-remote": true, "fetch": true, "merge-base": true}

// gh subcommand pairs allowed besides "api".
var ghReadOnly = map[string]bool{
	"issue view": true, "issue list": true,
	"pr view": true, "pr list": true, "pr checks": true, "pr diff": true,
	"repo view": true, "auth status": true,
	"run view": true, "run list": true,
}

// CheckReadOnly decides whether name+args is read-only. It is an
// allowlist: unknown commands are refused.
func CheckReadOnly(name string, args []string) error {
	refuse := func(why string) error {
		return fmt.Errorf("%w (%s %s: %s)", ErrWriteRefused, name, strings.Join(args, " "), why)
	}
	switch name {
	case "git":
		if len(args) == 0 {
			return refuse("no subcommand")
		}
		sub := args[0]
		if sub == "config" {
			if len(args) == 3 && args[1] == "--get" && !strings.HasPrefix(args[2], "-") {
				return nil
			}
			return refuse("only `git config --get <key>` is allowed")
		}
		if sub == "remote" {
			if len(args) == 1 || args[1] == "-v" || args[1] == "get-url" {
				return nil
			}
			return refuse("remote changes are not allowed")
		}
		if !gitReadOnly[sub] {
			return refuse("git " + sub + " is not on the read-only allowlist")
		}
		return nil
	case "gh":
		if len(args) == 0 {
			return refuse("no subcommand")
		}
		if args[0] == "api" {
			return checkGHAPI(args[1:], refuse)
		}
		if len(args) >= 2 && ghReadOnly[args[0]+" "+args[1]] {
			return nil
		}
		return refuse("gh " + strings.Join(args[:min(2, len(args))], " ") + " is not on the read-only allowlist")
	default:
		return refuse("only gh and git are allowed")
	}
}

func checkGHAPI(args []string, refuse func(string) error) error {
	var endpoint, method string
	hasFields := false
	var queries []string
	for i := 0; i < len(args); i++ {
		a := args[i]
		value := func() string {
			if i+1 < len(args) {
				i++
				return args[i]
			}
			return ""
		}
		switch {
		case a == "-X" || a == "--method":
			method = strings.ToUpper(value())
		case strings.HasPrefix(a, "--method="):
			method = strings.ToUpper(strings.TrimPrefix(a, "--method="))
		case a == "-f" || a == "-F" || a == "--field" || a == "--raw-field":
			hasFields = true
			if v := value(); strings.HasPrefix(v, "query=") {
				queries = append(queries, strings.TrimPrefix(v, "query="))
			}
		case a == "--input":
			return refuse("--input bodies cannot be inspected")
		case a == "-H" || a == "--header" || a == "--jq" || a == "-q" || a == "--template" || a == "-t" || a == "--cache" || a == "--hostname":
			value()
		case strings.HasPrefix(a, "-"):
			// boolean flags such as --paginate, --slurp, -i
		case endpoint == "":
			endpoint = a
		}
	}
	if endpoint == "" {
		return refuse("missing endpoint")
	}
	if endpoint == "graphql" {
		if method != "" && method != "POST" {
			return refuse("graphql must be POST")
		}
		if len(queries) == 0 {
			return refuse("graphql call without an inspectable query")
		}
		for _, q := range queries {
			if mutationRe.MatchString(q) {
				return refuse("graphql mutations are writes")
			}
		}
		return nil
	}
	if method == "" && hasFields {
		return refuse("fields without -X GET make gh send a POST")
	}
	if method != "" && method != "GET" {
		return refuse(method + " is a write")
	}
	return nil
}
