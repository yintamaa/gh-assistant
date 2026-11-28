package ghx

import (
	"context"
	"fmt"
	"regexp"
	"strings"
)

// Policy widens the read-only allowlist narrowly. The zero Policy is
// read-only.
type Policy struct {
	// LocalGit allows the local git operations the pipeline performs in a
	// checkout or worktree: clone, worktree add/remove/prune, add, commit,
	// merge, adding the fork remote. Commit-creating commands may carry a
	// "-c user.name=… -c user.email=…" identity prefix.
	LocalGit bool
	// GitHubWrites allows exactly the write commands the pipeline uses:
	// gh issue comment, gh pr comment, gh pr create (all with --body-file)
	// and git push of one branch to the fork remote.
	GitHubWrites bool
	// ForkRemote is the only remote git push may target.
	ForkRemote string
	// Protected lists branch names that are never pushed to (the upstream
	// default branch).
	Protected []string
	// AllowForcePush permits --force-with-lease on the job's branch (never
	// --force, never on a protected branch). Set only from profile.forcePush.
	AllowForcePush bool
}

// Guarded wraps a Runner and refuses every command the Policy does not allow.
type Guarded struct {
	Next   Runner
	Policy Policy
}

// Run implements Runner.
func (g Guarded) Run(ctx context.Context, dir, name string, args ...string) ([]byte, error) {
	if err := CheckCommand(name, args, g.Policy); err != nil {
		return nil, err
	}
	return g.Next.Run(ctx, dir, name, args...)
}

var (
	repoArgRe   = regexp.MustCompile(`^[A-Za-z0-9_.-]+/[A-Za-z0-9_.-]+$`)
	numberArgRe = regexp.MustCompile(`^[1-9][0-9]*$`)
	branchRe    = regexp.MustCompile(`^[A-Za-z0-9._/-]+$`)
	shaRe       = regexp.MustCompile(`^[0-9a-f]{7,64}$`)
	headArgRe   = regexp.MustCompile(`^[A-Za-z0-9_.-]+:[A-Za-z0-9._/-]+$`)
)

func validBranch(b string) bool {
	return branchRe.MatchString(b) && !strings.HasPrefix(b, "-") && !strings.Contains(b, "..") && !strings.HasSuffix(b, "/")
}

// CheckCommand decides whether name+args is allowed under p. Read-only
// commands are always allowed; everything else must match one of the narrow
// shapes below exactly. Unknown commands are refused.
func CheckCommand(name string, args []string, p Policy) error {
	ro := CheckReadOnly(name, args)
	if ro == nil {
		return nil
	}
	refuse := func(why string) error {
		return fmt.Errorf("%w (%s %s: %s)", ErrWriteRefused, name, strings.Join(args, " "), why)
	}
	switch name {
	case "git":
		if len(args) > 0 && args[0] == "push" {
			if !p.GitHubWrites {
				return ro
			}
			return checkPush(args[1:], p, refuse)
		}
		if p.LocalGit {
			if err := checkLocalGit(args, p, refuse); err == nil {
				return nil
			} else if !strings.Contains(err.Error(), "not a local git operation") {
				return err
			}
		}
	case "gh":
		if p.GitHubWrites && len(args) >= 2 {
			if err := checkGHWrite(args, refuse); err == nil {
				return nil
			} else if !strings.Contains(err.Error(), "not a pipeline write") {
				return err
			}
		}
	}
	return ro
}

// flagValues parses "--flag value" pairs after a fixed prefix. Every flag
// must be in allowed; positional arguments are returned separately.
func flagValues(args []string, allowed map[string]bool) (map[string]string, []string, error) {
	vals := map[string]string{}
	var pos []string
	for i := 0; i < len(args); i++ {
		a := args[i]
		if !strings.HasPrefix(a, "-") {
			pos = append(pos, a)
			continue
		}
		if !allowed[a] {
			return nil, nil, fmt.Errorf("flag %s is not allowed", a)
		}
		if _, dup := vals[a]; dup {
			return nil, nil, fmt.Errorf("flag %s repeated", a)
		}
		if a == "--draft" {
			vals[a] = "true"
			continue
		}
		if i+1 >= len(args) {
			return nil, nil, fmt.Errorf("flag %s needs a value", a)
		}
		i++
		vals[a] = args[i]
	}
	return vals, pos, nil
}

func checkGHWrite(args []string, refuse func(string) error) error {
	switch args[0] + " " + args[1] {
	case "issue comment", "pr comment":
		vals, pos, err := flagValues(args[2:], map[string]bool{"--repo": true, "--body-file": true})
		if err != nil {
			return refuse(err.Error())
		}
		if len(pos) != 1 || !numberArgRe.MatchString(pos[0]) || !repoArgRe.MatchString(vals["--repo"]) || vals["--body-file"] == "" || vals["--body-file"] == "-" {
			return refuse("comment needs <number> --repo owner/name --body-file <file>")
		}
		return nil
	case "pr create":
		vals, pos, err := flagValues(args[2:], map[string]bool{"--repo": true, "--base": true, "--head": true, "--title": true, "--body-file": true, "--draft": true})
		if err != nil {
			return refuse(err.Error())
		}
		if len(pos) != 0 || !repoArgRe.MatchString(vals["--repo"]) || !validBranch(vals["--base"]) || !headArgRe.MatchString(vals["--head"]) ||
			strings.TrimSpace(vals["--title"]) == "" || vals["--body-file"] == "" || vals["--body-file"] == "-" {
			return refuse("pr create needs --repo --base --head owner:branch --title --body-file")
		}
		return nil
	}
	return refuse("not a pipeline write")
}

// checkPush allows "git push <fork> <src>:refs/heads/<branch>" and, when the
// profile allows force-pushing, "--force-with-lease=refs/heads/<branch>:<sha>"
// for that same branch. Deletions, --force, --mirror, --all, --tags and any
// push to another remote or a protected branch are refused.
func checkPush(args []string, p Policy, refuse func(string) error) error {
	var lease string
	var pos []string
	for _, a := range args {
		switch {
		case a == "--no-follow-tags":
		case a == "--force-with-lease":
			return refuse("--force-with-lease needs refs/heads/<branch>:<sha>")
		case strings.HasPrefix(a, "--force-with-lease="):
			if lease != "" {
				return refuse("repeated --force-with-lease")
			}
			lease = strings.TrimPrefix(a, "--force-with-lease=")
			if lease == "" {
				return refuse("--force-with-lease needs refs/heads/<branch>:<sha>")
			}
		case strings.HasPrefix(a, "-"):
			return refuse("push flag " + a + " is not allowed")
		default:
			pos = append(pos, a)
		}
	}
	if len(pos) != 2 {
		return refuse("push needs exactly <remote> <src>:refs/heads/<branch>")
	}
	if p.ForkRemote == "" || pos[0] != p.ForkRemote {
		return refuse("push is only allowed to the fork remote")
	}
	src, dst, ok := strings.Cut(pos[1], ":")
	if !ok || strings.HasPrefix(pos[1], "+") || src == "" || !(src == "HEAD" || shaRe.MatchString(src)) {
		return refuse("refspec must be <sha or HEAD>:refs/heads/<branch> (no deletion, no + force)")
	}
	branch := strings.TrimPrefix(dst, "refs/heads/")
	if branch == dst || !validBranch(branch) {
		return refuse("destination must be refs/heads/<branch>")
	}
	for _, prot := range p.Protected {
		if strings.EqualFold(branch, prot) {
			return refuse("never push to the protected branch " + prot)
		}
	}
	if lease != "" {
		if !p.AllowForcePush {
			return refuse("force-push is not allowed by this profile")
		}
		ref, sha, ok := strings.Cut(lease, ":")
		if !ok || ref != "refs/heads/"+branch || !shaRe.MatchString(sha) {
			return refuse("--force-with-lease must name refs/heads/<branch>:<expected sha>")
		}
	}
	return nil
}

// stripIdentity removes a leading "-c user.name=X -c user.email=Y" pair.
func stripIdentity(args []string) ([]string, bool) {
	if len(args) >= 4 && args[0] == "-c" && args[2] == "-c" &&
		strings.HasPrefix(args[1], "user.name=") && strings.HasPrefix(args[3], "user.email=") &&
		!strings.ContainsAny(args[1]+args[3], "\n\r\x00") {
		return args[4:], true
	}
	return args, false
}

// checkLocalGit allows the local operations the pipeline performs.
func checkLocalGit(args []string, p Policy, refuse func(string) error) error {
	args, withIdentity := stripIdentity(args)
	if len(args) == 0 {
		return refuse("not a local git operation")
	}
	if args[0] == "--literal-pathspecs" {
		if withIdentity || len(args) < 2 || args[1] != "add" {
			return refuse("--literal-pathspecs is only allowed for add")
		}
		args = args[1:]
	}
	if withIdentity && args[0] != "commit" && args[0] != "merge" && args[0] != "rebase" {
		return refuse("an identity prefix is only allowed on commit, merge and rebase")
	}
	switch args[0] {
	case "clone":
		if len(args) == 3 && strings.HasPrefix(args[1], "https://github.com/") && !strings.HasPrefix(args[2], "-") {
			return nil
		}
		return refuse("clone needs https://github.com/<owner>/<repo>.git <dir>")
	case "worktree":
		if len(args) >= 2 {
			switch args[1] {
			case "add":
				// worktree add -b <branch> <path> <start>
				if len(args) == 6 && args[2] == "-b" && validBranch(args[3]) && !strings.HasPrefix(args[4], "-") && validBranch(strings.TrimPrefix(args[5], "origin/")) {
					return nil
				}
				// worktree add <path> <existing branch>
				if len(args) == 4 && !strings.HasPrefix(args[2], "-") && validBranch(args[3]) {
					return nil
				}
				// worktree add --detach <path> <start>
				if len(args) == 5 && args[2] == "--detach" && !strings.HasPrefix(args[3], "-") && validBranch(strings.TrimPrefix(args[4], "origin/")) {
					return nil
				}
			case "remove":
				if len(args) == 3 && !strings.HasPrefix(args[2], "-") {
					return nil
				}
			case "prune", "list":
				if len(args) == 2 {
					return nil
				}
			}
		}
		return refuse("worktree supports add -b <branch> <path> <start>, remove <path>, prune")
	case "config":
		return refuse("git config is never written")
	case "remote":
		if len(args) == 4 && args[1] == "add" && args[2] == p.ForkRemote && p.ForkRemote != "" && p.ForkRemote != "origin" && !strings.HasPrefix(args[3], "-") {
			return nil
		}
		return refuse("remote add is only allowed for the fork remote")
	case "add":
		// add -A -- <paths...>: only the paths the pipeline chose.
		if len(args) >= 4 && args[1] == "-A" && args[2] == "--" {
			for _, p := range args[3:] {
				if p == "" || strings.HasPrefix(p, ":") || strings.HasPrefix(p, "/") {
					return refuse("add paths must be plain relative paths")
				}
			}
			return nil
		}
		return refuse("add supports -A -- <paths> only")
	case "commit":
		if len(args) == 3 && args[1] == "-F" && !strings.HasPrefix(args[2], "-") {
			return nil
		}
		return refuse("commit supports -F <message file> only")
	case "merge":
		if len(args) == 2 && args[1] == "--abort" {
			return nil
		}
		if len(args) == 3 && args[1] == "--no-edit" && validBranch(args[2]) {
			return nil
		}
		return refuse("merge supports --no-edit <ref> and --abort")
	case "rebase":
		if !p.AllowForcePush {
			return refuse("rebase needs a profile that allows force-pushing")
		}
		if len(args) == 2 && validBranch(args[1]) {
			return nil
		}
		if len(args) == 2 && args[1] == "--abort" {
			return nil
		}
		return refuse("rebase supports <ref> and --abort")
	}
	return refuse("not a local git operation")
}
