package ghx

import (
	"context"
	"errors"
	"os"
	"strconv"
	"strings"

	"github.com/yintamaa/gh-assistant/internal/risk"
)

// Local git operations. They run through the same guarded runner as
// everything else; mutations need Policy.LocalGit.

func (c *Client) git(ctx context.Context, dir string, args ...string) (string, error) {
	out, err := c.runner.Run(ctx, dir, "git", args...)
	return strings.TrimSpace(string(out)), err
}

// Clone clones https://github.com/<repo>.git into dir.
func (c *Client) Clone(ctx context.Context, repo, dir string) error {
	if _, _, err := splitRepo(repo); err != nil {
		return err
	}
	_, err := c.git(ctx, "", "clone", "https://github.com/"+repo+".git", dir)
	return err
}

// Fetch fetches branch from remote into refs/remotes/<remote>/<branch>,
// explicitly, so single-branch clones whose fetch refspec does not cover the
// branch still get an up-to-date tracking ref.
func (c *Client) Fetch(ctx context.Context, dir, remote, branch string) error {
	_, err := c.git(ctx, dir, "fetch", remote, "+refs/heads/"+branch+":refs/remotes/"+remote+"/"+branch)
	return err
}

// WorktreeAdd creates path on a new branch from start.
func (c *Client) WorktreeAdd(ctx context.Context, checkout, path, branch, start string) error {
	_, err := c.git(ctx, checkout, "worktree", "add", "-b", branch, path, start)
	return err
}

// WorktreeAddExisting checks out an existing branch at path.
func (c *Client) WorktreeAddExisting(ctx context.Context, checkout, path, branch string) error {
	_, err := c.git(ctx, checkout, "worktree", "add", path, branch)
	return err
}

// WorktreeRemove removes a worktree and prunes stale entries.
func (c *Client) WorktreeRemove(ctx context.Context, checkout, path string) error {
	if _, err := c.git(ctx, checkout, "worktree", "remove", path); err != nil {
		return err
	}
	_, err := c.git(ctx, checkout, "worktree", "prune")
	return err
}

// WithIdentity returns a client whose commits (commit, merge, rebase) are
// attributed to name <email>. The identity travels as -c options on each
// command instead of being written into the repository's config, which a
// linked worktree shares with the user's own checkout.
func (c *Client) WithIdentity(name, email string) *Client {
	cp := *c
	cp.identity = nil
	if validIdentity(name) && validIdentity(email) {
		cp.identity = []string{"-c", "user.name=" + name, "-c", "user.email=" + email}
	}
	return &cp
}

func validIdentity(v string) bool {
	return v != "" && !strings.HasPrefix(v, "-") && !strings.ContainsAny(v, "\n\r\x00")
}

// gitAs runs a commit-creating git command with the client's identity.
func (c *Client) gitAs(ctx context.Context, dir string, args ...string) (string, error) {
	return c.git(ctx, dir, append(append([]string{}, c.identity...), args...)...)
}

// AddRemote adds the fork remote.
func (c *Client) AddRemote(ctx context.Context, dir, name, url string) error {
	_, err := c.git(ctx, dir, "remote", "add", name, url)
	return err
}

// Commit stages exactly paths (all changes to them, including deletions)
// and commits with message (passed via a file). Other files in the worktree
// are left alone.
func (c *Client) Commit(ctx context.Context, dir, message string, paths []string) error {
	if len(paths) > 0 {
		// Literal pathspecs: a name like "page[1].js" must not also match
		// "page1.js".
		if _, err := c.git(ctx, dir, append([]string{"--literal-pathspecs", "add", "-A", "--"}, paths...)...); err != nil {
			return err
		}
	}
	return withBodyFile(message, func(path string) error {
		_, err := c.gitAs(ctx, dir, "commit", "-F", path)
		return err
	})
}

// ErrConflict means a merge stopped with conflicts.
var ErrConflict = errors.New("merge conflict")

// Merge merges ref with --no-edit. On conflicts it returns ErrConflict and
// leaves the merge in progress so an agent can resolve it.
func (c *Client) Merge(ctx context.Context, dir, ref string) error {
	_, err := c.gitAs(ctx, dir, "merge", "--no-edit", ref)
	if err != nil {
		if files, _ := c.ConflictFiles(ctx, dir); len(files) > 0 {
			return ErrConflict
		}
	}
	return err
}

// MergeAbort aborts an in-progress merge.
func (c *Client) MergeAbort(ctx context.Context, dir string) error {
	_, err := c.git(ctx, dir, "merge", "--abort")
	return err
}

// Rebase rebases onto ref (profiles with forcePush only).
func (c *Client) Rebase(ctx context.Context, dir, ref string) error {
	_, err := c.gitAs(ctx, dir, "rebase", ref)
	return err
}

// ConflictFiles lists unmerged paths.
func (c *Client) ConflictFiles(ctx context.Context, dir string) ([]string, error) {
	// -z: raw paths, not quoted escapes, so non-ASCII names open correctly.
	out, err := c.runner.Run(ctx, dir, "git", "diff", "--name-only", "-z", "--diff-filter=U")
	if err != nil {
		return nil, err
	}
	var files []string
	for _, f := range strings.Split(string(out), "\x00") {
		if f != "" {
			files = append(files, f)
		}
	}
	return files, nil
}

// HeadSHA returns the commit at HEAD.
func (c *Client) HeadSHA(ctx context.Context, dir string) (string, error) {
	return c.git(ctx, dir, "rev-parse", "HEAD")
}

// RevParse resolves a ref.
func (c *Client) RevParse(ctx context.Context, dir, ref string) (string, error) {
	return c.git(ctx, dir, "rev-parse", "--verify", "--quiet", ref+"^{commit}")
}

// Dirty reports uncommitted changes, including untracked files.
func (c *Client) Dirty(ctx context.Context, dir string) (bool, error) {
	out, err := c.git(ctx, dir, "status", "--porcelain")
	return out != "", err
}

// DirtyTracked reports uncommitted changes to tracked files only (untracked
// build output does not count).
func (c *Client) DirtyTracked(ctx context.Context, dir string) (bool, error) {
	out, err := c.git(ctx, dir, "status", "--porcelain", "--untracked-files=no")
	return out != "", err
}

// Status lists paths with changes (tracked or untracked) and, separately,
// the untracked ones, from `git status --porcelain -z`.
func (c *Client) Status(ctx context.Context, dir string) (changed, untracked []string, err error) {
	// --untracked-files=all lists files, not collapsed new directories, so an
	// agent's new file and verify output in the same new directory stay apart.
	out, err := c.runner.Run(ctx, dir, "git", "status", "--porcelain", "-z", "--untracked-files=all")
	if err != nil {
		return nil, nil, err
	}
	fields := strings.Split(string(out), "\x00")
	for i := 0; i < len(fields); i++ {
		f := fields[i]
		if len(f) < 4 {
			continue
		}
		xy, path := f[:2], f[3:]
		changed = append(changed, path)
		if xy == "??" {
			untracked = append(untracked, path)
		}
		if xy[0] == 'R' || xy[0] == 'C' {
			i++ // the original path follows a rename or copy
			if i < len(fields) && fields[i] != "" {
				changed = append(changed, fields[i])
			}
		}
	}
	return changed, untracked, nil
}

// TrackedDiff returns the uncommitted changes to tracked files (staged and
// unstaged) as a patch.
func (c *Client) TrackedDiff(ctx context.Context, dir string) (string, error) {
	return c.git(ctx, dir, "diff", "HEAD")
}

// Diff returns the diff of HEAD against base (merge-base form).
func (c *Client) Diff(ctx context.Context, dir, base string) (string, error) {
	return c.git(ctx, dir, "diff", base+"...HEAD")
}

// DiffStat lists the files HEAD changes against base (merge-base form) with
// the lines added and deleted; binary files count as zero lines. Renames
// are listed as a deletion and an addition, so both paths are graded.
func (c *Client) DiffStat(ctx context.Context, dir, base string) ([]risk.FileStat, error) {
	// Submodule pointer changes count whatever diff.ignoreSubmodules says.
	out, err := c.git(ctx, dir, "diff", "--numstat", "-z", "--no-renames", "--ignore-submodules=none", base+"...HEAD")
	if err != nil {
		return nil, err
	}
	return parseNumstat(out), nil
}

// parseNumstat reads `git diff --numstat -z`: "added\tdeleted\tpath\x00",
// or for a rename "added\tdeleted\t\x00old\x00new\x00" (the new path counts).
func parseNumstat(out string) []risk.FileStat {
	var files []risk.FileStat
	fields := strings.Split(out, "\x00")
	for i := 0; i < len(fields); i++ {
		parts := strings.SplitN(fields[i], "\t", 3)
		if len(parts) != 3 {
			continue
		}
		added, _ := strconv.Atoi(parts[0])
		deleted, _ := strconv.Atoi(parts[1])
		path := parts[2]
		if path == "" && i+2 < len(fields) {
			path = fields[i+2]
			i += 2
		}
		if path != "" {
			files = append(files, risk.FileStat{Path: path, Added: added, Deleted: deleted})
		}
	}
	return files
}

// CommitsAhead counts commits on HEAD that are not on base.
func (c *Client) CommitsAhead(ctx context.Context, dir, base string) (string, error) {
	return c.git(ctx, dir, "log", "--oneline", base+"..HEAD")
}

// IsAncestor reports whether a is an ancestor of b.
func (c *Client) IsAncestor(ctx context.Context, dir, a, b string) bool {
	_, err := c.git(ctx, dir, "merge-base", "--is-ancestor", a, b)
	return err == nil
}

// RemoteBranchSHA returns the sha of refs/heads/<branch> on remote, or ""
// when the branch does not exist.
func (c *Client) RemoteBranchSHA(ctx context.Context, dir, remote, branch string) (string, error) {
	out, err := c.git(ctx, dir, "ls-remote", remote, "refs/heads/"+branch)
	if err != nil {
		return "", err
	}
	for _, line := range strings.Split(out, "\n") {
		if f := strings.Fields(line); len(f) == 2 && f[1] == "refs/heads/"+branch {
			return f[0], nil
		}
	}
	return "", nil
}

// RemotePushURLs returns every URL git push uses for remote (all pushurl
// entries, or the url when none is set).
func (c *Client) RemotePushURLs(ctx context.Context, dir, remote string) ([]string, error) {
	out, err := c.git(ctx, dir, "remote", "get-url", "--push", "--all", remote)
	if err != nil {
		return nil, err
	}
	return strings.Split(out, "\n"), nil
}

// ConfigValue reads one raw git config value in dir ("" when unset).
func (c *Client) ConfigValue(ctx context.Context, dir, key string) string {
	out, err := c.git(ctx, dir, "config", "--get", key)
	if err != nil {
		return ""
	}
	return out
}

// WorktreeInfo returns the top-level directory, current branch and common
// git directory of the repository containing dir.
func (c *Client) WorktreeInfo(ctx context.Context, dir string) (top, branch, common string, err error) {
	if top, err = c.git(ctx, dir, "rev-parse", "--show-toplevel"); err != nil {
		return
	}
	if branch, err = c.git(ctx, dir, "rev-parse", "--abbrev-ref", "HEAD"); err != nil {
		return
	}
	common, err = c.git(ctx, dir, "rev-parse", "--path-format=absolute", "--git-common-dir")
	return
}

// WorktreeAddDetached creates a detached, throwaway worktree at start (used
// as a clean read-only snapshot for triage).
func (c *Client) WorktreeAddDetached(ctx context.Context, checkout, path, start string) error {
	_, err := c.git(ctx, checkout, "worktree", "add", "--detach", path, start)
	return err
}

// Exists reports whether path exists.
func Exists(path string) bool {
	_, err := os.Stat(path)
	return err == nil
}
