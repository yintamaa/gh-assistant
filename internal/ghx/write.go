package ghx

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/url"
	"os"
	"strconv"
	"strings"
	"time"
)

// NewGuardedClient wraps runner in a Guarded runner with policy p. It is the
// only way to obtain a client that may run local git mutations or the
// pipeline's GitHub writes; NewClient stays read-only.
func NewGuardedClient(runner Runner, p Policy) *Client {
	if runner == nil {
		runner = ExecRunner{}
	}
	return &Client{runner: Guarded{Next: runner, Policy: p}}
}

// withBodyFile writes body to a private temp file for --body-file. Bodies
// never travel as command-line arguments, so no text reaches a shell or an
// argument parser.
func withBodyFile(body string, fn func(path string) error) error {
	f, err := os.CreateTemp("", "gh-assistant-body-*.md")
	if err != nil {
		return err
	}
	defer os.Remove(f.Name())
	if _, err := f.WriteString(body); err != nil {
		f.Close()
		return err
	}
	if err := f.Close(); err != nil {
		return err
	}
	return fn(f.Name())
}

func lastLine(out []byte) string {
	lines := strings.Split(strings.TrimSpace(string(out)), "\n")
	return strings.TrimSpace(lines[len(lines)-1])
}

// PostIssueComment comments on an issue and returns the URL gh prints.
func (c *Client) PostIssueComment(ctx context.Context, repo string, number int, body string) (string, error) {
	return c.comment(ctx, "issue", repo, number, body)
}

// PostPRComment comments on a pull request.
func (c *Client) PostPRComment(ctx context.Context, repo string, number int, body string) (string, error) {
	return c.comment(ctx, "pr", repo, number, body)
}

func (c *Client) comment(ctx context.Context, kind, repo string, number int, body string) (string, error) {
	var url string
	err := withBodyFile(body, func(path string) error {
		out, err := c.runner.Run(ctx, "", "gh", kind, "comment", strconv.Itoa(number), "--repo", repo, "--body-file", path)
		url = lastLine(out)
		return err
	})
	return url, err
}

// CreatePR opens a pull request and returns its URL.
func (c *Client) CreatePR(ctx context.Context, repo, base, head, title, body string, draft bool) (string, error) {
	var url string
	err := withBodyFile(body, func(path string) error {
		args := []string{"pr", "create", "--repo", repo, "--base", base, "--head", head, "--title", title, "--body-file", path}
		if draft {
			args = append(args, "--draft")
		}
		out, err := c.runner.Run(ctx, "", "gh", args...)
		url = lastLine(out)
		return err
	})
	return url, err
}

// Push pushes src (a sha or HEAD) to refs/heads/<branch> on remote. A
// non-empty lease adds --force-with-lease for that branch, which the policy
// only allows for profiles with forcePush.
func (c *Client) Push(ctx context.Context, dir, remote, src, branch, lease string) error {
	// --no-follow-tags: push.followTags in the user's config would otherwise
	// push tags nobody asked for.
	args := []string{"push", "--no-follow-tags", remote, src + ":refs/heads/" + branch}
	if lease != "" {
		args = append(args, "--force-with-lease=refs/heads/"+branch+":"+lease)
	}
	_, err := c.runner.Run(ctx, dir, "git", args...)
	return err
}

// IssueComment is one issue or PR conversation comment.
type IssueComment struct {
	ID        int64     `json:"id"`
	Body      string    `json:"body"`
	URL       string    `json:"html_url"`
	CreatedAt time.Time `json:"created_at"`
	UpdatedAt time.Time `json:"updated_at"`
	User      struct {
		Login string `json:"login"`
		Type  string `json:"type"`
	} `json:"user"`
	AuthorAssociation string `json:"author_association"`
}

// getPaginated reads every page of a GET endpoint returning JSON arrays.
func getPaginated[T any](ctx context.Context, c *Client, endpoint string) ([]T, error) {
	data, err := c.runner.Run(ctx, "", "gh", "api", "--paginate", endpoint)
	if notFound(err) {
		return nil, fmt.Errorf("%s: %w", endpoint, ErrNotFound)
	}
	if err != nil {
		return nil, err
	}
	var out []T
	dec := json.NewDecoder(strings.NewReader(string(data)))
	for {
		var page []T
		if err := dec.Decode(&page); errors.Is(err, io.EOF) {
			break
		} else if err != nil {
			return nil, fmt.Errorf("decode %s: %w", endpoint, err)
		}
		out = append(out, page...)
	}
	return out, nil
}

// IssueComments lists all conversation comments on an issue or PR.
func (c *Client) IssueComments(ctx context.Context, repo string, number int) ([]IssueComment, error) {
	owner, name, err := splitRepo(repo)
	if err != nil {
		return nil, err
	}
	return getPaginated[IssueComment](ctx, c, fmt.Sprintf("repos/%s/%s/issues/%d/comments?per_page=100", owner, name, number))
}

// ReviewComment is an inline review comment on a PR diff.
type ReviewComment struct {
	ID        int64     `json:"id"`
	Body      string    `json:"body"`
	Path      string    `json:"path"`
	Line      int       `json:"line"`
	URL       string    `json:"html_url"`
	CreatedAt time.Time `json:"created_at"`
	User      struct {
		Login string `json:"login"`
	} `json:"user"`
}

// ReviewComments lists inline review comments on a PR.
func (c *Client) ReviewComments(ctx context.Context, repo string, number int) ([]ReviewComment, error) {
	owner, name, err := splitRepo(repo)
	if err != nil {
		return nil, err
	}
	return getPaginated[ReviewComment](ctx, c, fmt.Sprintf("repos/%s/%s/pulls/%d/comments?per_page=100", owner, name, number))
}

// Review is a submitted PR review.
type Review struct {
	ID    int64  `json:"id"`
	State string `json:"state"`
	Body  string `json:"body"`
	User  struct {
		Login string `json:"login"`
	} `json:"user"`
	SubmittedAt time.Time `json:"submitted_at"`
}

// Reviews lists submitted reviews on a PR.
func (c *Client) Reviews(ctx context.Context, repo string, number int) ([]Review, error) {
	owner, name, err := splitRepo(repo)
	if err != nil {
		return nil, err
	}
	return getPaginated[Review](ctx, c, fmt.Sprintf("repos/%s/%s/pulls/%d/reviews?per_page=100", owner, name, number))
}

// PRInfo is a pull request found by head branch.
type PRInfo struct {
	Number      int    `json:"number"`
	URL         string `json:"url"`
	State       string `json:"state"`
	BaseRefName string `json:"baseRefName"`
	HeadRefName string `json:"headRefName"`
	HeadRefOid  string `json:"headRefOid"`
	HeadOwner   struct {
		Login string `json:"login"`
	} `json:"headRepositoryOwner"`
	Body string `json:"body"`
}

// FindPRs returns the PRs in repo (any state) whose head is exactly
// headOwner:branch. The REST filter matches owner and branch on the server,
// so other forks' PRs with the same branch name cannot crowd ours out.
func (c *Client) FindPRs(ctx context.Context, repo, headOwner, branch string) ([]PRInfo, error) {
	owner, name, err := splitRepo(repo)
	if err != nil {
		return nil, err
	}
	if !validBranch(branch) || headOwner == "" || strings.ContainsAny(headOwner, "/:?&# ") {
		return nil, fmt.Errorf("invalid head %s:%s", headOwner, branch)
	}
	ep := fmt.Sprintf("repos/%s/%s/pulls?state=all&per_page=100&head=%s", owner, name, url.QueryEscape(headOwner+":"+branch))
	type restPR struct {
		Number   int     `json:"number"`
		URL      string  `json:"html_url"`
		State    string  `json:"state"`
		MergedAt *string `json:"merged_at"`
		Body     string  `json:"body"`
		Base     struct {
			Ref string `json:"ref"`
		} `json:"base"`
		Head struct {
			Ref  string `json:"ref"`
			SHA  string `json:"sha"`
			Repo *struct {
				Owner struct {
					Login string `json:"login"`
				} `json:"owner"`
			} `json:"repo"`
		} `json:"head"`
	}
	prs, err := getPaginated[restPR](ctx, c, ep)
	if err != nil {
		return nil, err
	}
	var mine []PRInfo
	for _, p := range prs {
		if p.Head.Ref != branch || p.Head.Repo == nil || !strings.EqualFold(p.Head.Repo.Owner.Login, headOwner) {
			continue
		}
		info := PRInfo{Number: p.Number, URL: p.URL, BaseRefName: p.Base.Ref, HeadRefName: p.Head.Ref, HeadRefOid: p.Head.SHA, Body: p.Body}
		switch {
		case p.State == "open":
			info.State = "OPEN"
		case p.MergedAt != nil:
			info.State = "MERGED"
		default:
			info.State = "CLOSED"
		}
		info.HeadOwner.Login = p.Head.Repo.Owner.Login
		mine = append(mine, info)
	}
	return mine, nil
}

// CheckRun is one status check on a commit.
type CheckRun struct {
	Name       string `json:"name"`
	Status     string `json:"status"`
	Conclusion string `json:"conclusion"`
	DetailsURL string `json:"details_url"`
	HeadSHA    string `json:"head_sha"`
}

// CheckRuns lists check runs for a ref.
func (c *Client) CheckRuns(ctx context.Context, repo, ref string) ([]CheckRun, error) {
	owner, name, err := splitRepo(repo)
	if err != nil {
		return nil, err
	}
	if !validBranch(ref) && !shaRe.MatchString(ref) {
		return nil, fmt.Errorf("invalid ref %q", ref)
	}
	endpoint := fmt.Sprintf("repos/%s/%s/commits/%s/check-runs?per_page=100", owner, name, ref)
	data, err := c.runner.Run(ctx, "", "gh", "api", "--paginate", endpoint)
	if err != nil {
		return nil, err
	}
	// --paginate prints one object per page.
	var out []CheckRun
	dec := json.NewDecoder(strings.NewReader(string(data)))
	for {
		var page struct {
			CheckRuns []CheckRun `json:"check_runs"`
		}
		if err := dec.Decode(&page); errors.Is(err, io.EOF) {
			break
		} else if err != nil {
			return nil, fmt.Errorf("decode %s: %w", endpoint, err)
		}
		out = append(out, page.CheckRuns...)
	}
	return out, nil
}

// CommitStatuses returns the legacy commit statuses (external CI) for ref as
// check runs: a failing or erroring status becomes a "failure" conclusion.
func (c *Client) CommitStatuses(ctx context.Context, repo, ref string) ([]CheckRun, error) {
	owner, name, err := splitRepo(repo)
	if err != nil {
		return nil, err
	}
	if !validBranch(ref) && !shaRe.MatchString(ref) {
		return nil, fmt.Errorf("invalid ref %q", ref)
	}
	type status struct {
		Context   string `json:"context"`
		State     string `json:"state"`
		TargetURL string `json:"target_url"`
	}
	endpoint := fmt.Sprintf("repos/%s/%s/commits/%s/status?per_page=100", owner, name, ref)
	data, err := c.runner.Run(ctx, "", "gh", "api", "--paginate", endpoint)
	if err != nil {
		return nil, err
	}
	var all []status
	dec := json.NewDecoder(strings.NewReader(string(data)))
	for {
		var page struct {
			Statuses []status `json:"statuses"`
		}
		if err := dec.Decode(&page); errors.Is(err, io.EOF) {
			break
		} else if err != nil {
			return nil, fmt.Errorf("decode %s: %w", endpoint, err)
		}
		all = append(all, page.Statuses...)
	}
	out := make([]CheckRun, 0, len(all))
	for _, st := range all {
		cr := CheckRun{Name: st.Context, Status: "completed", Conclusion: st.State, DetailsURL: st.TargetURL, HeadSHA: ref}
		if st.State == "pending" {
			cr.Status = "in_progress"
		}
		if st.State == "error" {
			cr.Conclusion = "failure"
		}
		out = append(out, cr)
	}
	return out, nil
}

// PRStatus is what babysit reads about a PR.
type PRStatus struct {
	Number           int    `json:"number"`
	URL              string `json:"url"`
	State            string `json:"state"` // OPEN, CLOSED, MERGED
	Mergeable        string `json:"mergeable"`
	MergeStateStatus string `json:"mergeStateStatus"`
	HeadRefOid       string `json:"headRefOid"`
	BaseRefName      string `json:"baseRefName"`
	ReviewDecision   string `json:"reviewDecision"`
}

// PRStatus reads a PR's state.
func (c *Client) PRStatus(ctx context.Context, repo string, number int) (PRStatus, error) {
	out, err := c.runner.Run(ctx, "", "gh", "pr", "view", strconv.Itoa(number), "--repo", repo,
		"--json", "number,url,state,mergeable,mergeStateStatus,headRefOid,baseRefName,reviewDecision")
	if err != nil {
		return PRStatus{}, err
	}
	var st PRStatus
	if err := json.Unmarshal(out, &st); err != nil {
		return PRStatus{}, fmt.Errorf("decode pr view: %w", err)
	}
	return st, nil
}

// CommitSHAs returns the latest commit SHAs on ref.
func (c *Client) CommitSHAs(ctx context.Context, repo, ref string, n int) ([]string, error) {
	owner, name, err := splitRepo(repo)
	if err != nil {
		return nil, err
	}
	var commits []struct {
		SHA string `json:"sha"`
	}
	ep := fmt.Sprintf("repos/%s/%s/commits?per_page=%d&sha=%s", owner, name, n, ref)
	if err := c.getJSON(ctx, ep, &commits); err != nil {
		return nil, err
	}
	out := make([]string, 0, len(commits))
	for _, cm := range commits {
		out = append(out, cm.SHA)
	}
	return out, nil
}

// FailedRunLog returns the tail of the failed steps' log of a workflow run.
func (c *Client) FailedRunLog(ctx context.Context, repo, runID string) (string, error) {
	if _, _, err := splitRepo(repo); err != nil {
		return "", err
	}
	if !numberArgRe.MatchString(runID) {
		return "", fmt.Errorf("invalid run id %q", runID)
	}
	out, err := c.runner.Run(ctx, "", "gh", "run", "view", runID, "--repo", repo, "--log-failed")
	if len(out) > 20*1024 {
		out = out[len(out)-20*1024:]
	}
	return string(out), err
}
