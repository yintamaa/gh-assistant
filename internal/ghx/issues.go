package ghx

import (
	"context"
	"encoding/json"
	"fmt"
	"strconv"
	"strings"
	"time"
)

// Client reads GitHub through gh. Its Runner is always wrapped in ReadOnly.
type Client struct {
	runner Runner
	// identity is prepended as "-c user.name=… -c user.email=…" to the git
	// commands that create commits, so the user's repository config is never
	// rewritten.
	identity []string
}

// NewClient wraps runner in the read-only guard; nil means real processes.
func NewClient(runner Runner) *Client {
	if runner == nil {
		runner = ExecRunner{}
	}
	return &Client{runner: ReadOnly{Next: runner}}
}

// Comment is one issue comment.
type Comment struct {
	Author            string    `json:"author"`
	AuthorAssociation string    `json:"authorAssociation"`
	Body              string    `json:"body"`
	CreatedAt         time.Time `json:"createdAt"`
}

// PRRef is a pull request linked to an issue through the timeline.
type PRRef struct {
	Number int    `json:"number"`
	State  string `json:"state"`
	URL    string `json:"url"`
	// Repo is owner/name; cross-references can come from forks.
	Repo string `json:"repo"`
}

// Issue is the projection scan and plan need.
type Issue struct {
	Number            int       `json:"number"`
	Title             string    `json:"title"`
	Body              string    `json:"body"`
	URL               string    `json:"url"`
	CreatedAt         time.Time `json:"createdAt"`
	UpdatedAt         time.Time `json:"updatedAt"`
	Author            string    `json:"author"`
	AuthorAssociation string    `json:"authorAssociation"`
	Assignees         []string  `json:"assignees"`
	Labels            []string  `json:"labels"`
	Comments          []Comment `json:"comments"`
	// CommentsTotal is the issue's total; only the last 50 are fetched.
	CommentsTotal int     `json:"commentsTotal"`
	LinkedPRs     []PRRef `json:"linkedPRs"`
}

// MaxIssueLabels is how many labels the issue queries read (labels(first:30)
// in issueFields); an issue with that many may have more.
const MaxIssueLabels = 30

const issueFields = `number title url body createdAt updatedAt authorAssociation
author{login}
assignees(first:10){nodes{login}}
labels(first:30){nodes{name}}
comments(last:50){totalCount nodes{author{login} authorAssociation body createdAt}}
closedByPullRequestsReferences(first:10,includeClosedPrs:true){nodes{number state url repository{nameWithOwner}}}
timelineItems(last:50,itemTypes:[CROSS_REFERENCED_EVENT,CONNECTED_EVENT]){nodes{__typename
  ... on CrossReferencedEvent{source{__typename ... on PullRequest{number state url repository{nameWithOwner}}}}
  ... on ConnectedEvent{subject{__typename ... on PullRequest{number state url repository{nameWithOwner}}}}}}`

const openIssuesQuery = `query($owner:String!,$name:String!,$first:Int!,$after:String){
repository(owner:$owner,name:$name){issues(states:OPEN,first:$first,after:$after,orderBy:{field:CREATED_AT,direction:DESC}){
pageInfo{hasNextPage endCursor} nodes{` + issueFields + `}}}}`

const issueQuery = `query($owner:String!,$name:String!,$number:Int!){
repository(owner:$owner,name:$name){issue(number:$number){state ` + issueFields + `}}}`

type gqlIssue struct {
	Number            int       `json:"number"`
	Title             string    `json:"title"`
	URL               string    `json:"url"`
	Body              string    `json:"body"`
	State             string    `json:"state"`
	CreatedAt         time.Time `json:"createdAt"`
	UpdatedAt         time.Time `json:"updatedAt"`
	AuthorAssociation string    `json:"authorAssociation"`
	Author            *struct {
		Login string `json:"login"`
	} `json:"author"`
	Assignees struct {
		Nodes []struct {
			Login string `json:"login"`
		} `json:"nodes"`
	} `json:"assignees"`
	Labels struct {
		Nodes []struct {
			Name string `json:"name"`
		} `json:"nodes"`
	} `json:"labels"`
	Comments struct {
		TotalCount int `json:"totalCount"`
		Nodes      []struct {
			Author *struct {
				Login string `json:"login"`
			} `json:"author"`
			AuthorAssociation string    `json:"authorAssociation"`
			Body              string    `json:"body"`
			CreatedAt         time.Time `json:"createdAt"`
		} `json:"nodes"`
	} `json:"comments"`
	ClosedBy struct {
		Nodes []gqlPR `json:"nodes"`
	} `json:"closedByPullRequestsReferences"`
	Timeline struct {
		Nodes []struct {
			Type    string `json:"__typename"`
			Source  *gqlPR `json:"source"`
			Subject *gqlPR `json:"subject"`
		} `json:"nodes"`
	} `json:"timelineItems"`
}

type gqlPR struct {
	Type       string `json:"__typename"`
	Number     int    `json:"number"`
	State      string `json:"state"`
	URL        string `json:"url"`
	Repository *struct {
		NameWithOwner string `json:"nameWithOwner"`
	} `json:"repository"`
}

func login(a *struct {
	Login string `json:"login"`
}) string {
	if a == nil {
		return "ghost"
	}
	return a.Login
}

func (g gqlIssue) project() Issue {
	is := Issue{
		Number: g.Number, Title: g.Title, Body: g.Body, URL: g.URL,
		CreatedAt: g.CreatedAt, UpdatedAt: g.UpdatedAt,
		Author: login(g.Author), AuthorAssociation: g.AuthorAssociation,
		CommentsTotal: g.Comments.TotalCount,
	}
	for _, a := range g.Assignees.Nodes {
		is.Assignees = append(is.Assignees, a.Login)
	}
	for _, l := range g.Labels.Nodes {
		is.Labels = append(is.Labels, l.Name)
	}
	for _, c := range g.Comments.Nodes {
		is.Comments = append(is.Comments, Comment{Author: login(c.Author), AuthorAssociation: c.AuthorAssociation, Body: c.Body, CreatedAt: c.CreatedAt})
	}
	seen := map[string]bool{}
	var refs []*gqlPR
	for i := range g.ClosedBy.Nodes {
		g.ClosedBy.Nodes[i].Type = "PullRequest"
		refs = append(refs, &g.ClosedBy.Nodes[i])
	}
	for _, n := range g.Timeline.Nodes {
		pr := n.Source
		if pr == nil {
			pr = n.Subject
		}
		refs = append(refs, pr)
	}
	for _, pr := range refs {
		if pr == nil || pr.Type != "PullRequest" {
			continue
		}
		ref := PRRef{Number: pr.Number, State: pr.State, URL: pr.URL}
		if pr.Repository != nil {
			ref.Repo = pr.Repository.NameWithOwner
		}
		key := ref.Repo + "#" + strconv.Itoa(ref.Number)
		if seen[key] {
			continue
		}
		seen[key] = true
		is.LinkedPRs = append(is.LinkedPRs, ref)
	}
	return is
}

// ParseIssuesPage decodes one page of the open-issues query.
func ParseIssuesPage(data []byte) (issues []Issue, next string, err error) {
	var resp struct {
		Data struct {
			Repository *struct {
				Issues struct {
					PageInfo struct {
						HasNextPage bool   `json:"hasNextPage"`
						EndCursor   string `json:"endCursor"`
					} `json:"pageInfo"`
					Nodes []gqlIssue `json:"nodes"`
				} `json:"issues"`
			} `json:"repository"`
		} `json:"data"`
		Errors []struct {
			Message string `json:"message"`
		} `json:"errors"`
	}
	if err := json.Unmarshal(data, &resp); err != nil {
		return nil, "", fmt.Errorf("decode issues: %w", err)
	}
	if len(resp.Errors) > 0 {
		return nil, "", fmt.Errorf("graphql: %s", resp.Errors[0].Message)
	}
	if resp.Data.Repository == nil {
		return nil, "", fmt.Errorf("repository not found")
	}
	for _, n := range resp.Data.Repository.Issues.Nodes {
		issues = append(issues, n.project())
	}
	if resp.Data.Repository.Issues.PageInfo.HasNextPage {
		next = resp.Data.Repository.Issues.PageInfo.EndCursor
	}
	return issues, next, nil
}

func splitRepo(upstream string) (string, string, error) {
	owner, name, ok := strings.Cut(upstream, "/")
	if !ok || owner == "" || name == "" || strings.HasPrefix(owner, "-") {
		return "", "", fmt.Errorf("invalid upstream %q", upstream)
	}
	return owner, name, nil
}

// OpenIssues lists up to limit open issues, newest first.
func (c *Client) OpenIssues(ctx context.Context, upstream string, limit int) ([]Issue, error) {
	owner, name, err := splitRepo(upstream)
	if err != nil {
		return nil, err
	}
	if limit <= 0 {
		limit = 100
	}
	var out []Issue
	after := ""
	for len(out) < limit {
		first := min(50, limit-len(out))
		args := []string{"api", "graphql", "-f", "query=" + openIssuesQuery, "-f", "owner=" + owner, "-f", "name=" + name, "-F", "first=" + strconv.Itoa(first)}
		if after != "" {
			args = append(args, "-f", "after="+after)
		}
		data, err := c.runner.Run(ctx, "", "gh", args...)
		if err != nil {
			return nil, err
		}
		page, next, err := ParseIssuesPage(data)
		if err != nil {
			return nil, err
		}
		out = append(out, page...)
		if next == "" {
			break
		}
		after = next
	}
	return out, nil
}

// GetIssue reads one issue. It also returns the issue state (OPEN/CLOSED).
func (c *Client) GetIssue(ctx context.Context, upstream string, number int) (Issue, string, error) {
	owner, name, err := splitRepo(upstream)
	if err != nil {
		return Issue{}, "", err
	}
	data, err := c.runner.Run(ctx, "", "gh", "api", "graphql", "-f", "query="+issueQuery, "-f", "owner="+owner, "-f", "name="+name, "-F", "number="+strconv.Itoa(number))
	if err != nil {
		return Issue{}, "", err
	}
	var resp struct {
		Data struct {
			Repository *struct {
				Issue *gqlIssue `json:"issue"`
			} `json:"repository"`
		} `json:"data"`
		Errors []struct {
			Message string `json:"message"`
		} `json:"errors"`
	}
	if err := json.Unmarshal(data, &resp); err != nil {
		return Issue{}, "", fmt.Errorf("decode issue: %w", err)
	}
	if len(resp.Errors) > 0 {
		return Issue{}, "", fmt.Errorf("graphql: %s", resp.Errors[0].Message)
	}
	if resp.Data.Repository == nil || resp.Data.Repository.Issue == nil {
		return Issue{}, "", fmt.Errorf("%s#%d not found (or it is a pull request)", upstream, number)
	}
	return resp.Data.Repository.Issue.project(), resp.Data.Repository.Issue.State, nil
}

// RemoteURL returns the URL of a git remote in dir.
func (c *Client) RemoteURL(ctx context.Context, dir, remote string) (string, error) {
	if remote == "" || strings.HasPrefix(remote, "-") {
		return "", fmt.Errorf("invalid remote %q", remote)
	}
	out, err := c.runner.Run(ctx, dir, "git", "remote", "get-url", remote)
	if err != nil {
		return "", err
	}
	return strings.TrimSpace(string(out)), nil
}
