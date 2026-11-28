package ghx

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestCheckReadOnly(t *testing.T) {
	tests := []struct {
		name string
		cmd  []string
		ok   bool
	}{
		{"graphql query", []string{"gh", "api", "graphql", "-f", "query=query{viewer{login}}"}, true},
		{"graphql mutation", []string{"gh", "api", "graphql", "-f", "query=mutation{addComment(input:{}){clientMutationId}}"}, false},
		{"graphql mutation lowercase hidden", []string{"gh", "api", "graphql", "-F", "owner=x", "-f", "query= Mutation M { x }"}, false},
		{"graphql without query", []string{"gh", "api", "graphql", "--input", "body.json"}, false},
		{"rest get", []string{"gh", "api", "repos/o/r/issues/1/timeline", "--paginate"}, true},
		{"rest get explicit with fields", []string{"gh", "api", "-X", "GET", "repos/o/r/issues", "-f", "state=open"}, true},
		{"rest implicit post", []string{"gh", "api", "repos/o/r/issues/1/comments", "-f", "body=hi"}, false},
		{"rest patch", []string{"gh", "api", "--method=PATCH", "repos/o/r/issues/1"}, false},
		{"rest delete", []string{"gh", "api", "-X", "delete", "repos/o/r/issues/comments/1"}, false},
		{"issue comment", []string{"gh", "issue", "comment", "1", "--body", "Claim:"}, false},
		{"issue edit", []string{"gh", "issue", "edit", "1", "--add-assignee", "@me"}, false},
		{"pr create", []string{"gh", "pr", "create", "--fill"}, false},
		{"pr merge", []string{"gh", "pr", "merge", "1"}, false},
		{"issue view", []string{"gh", "issue", "view", "1", "--json", "title"}, true},
		{"pr checks", []string{"gh", "pr", "checks", "1"}, true},
		{"repo fork", []string{"gh", "repo", "fork"}, false},
		{"git push", []string{"git", "push", "fork", "HEAD"}, false},
		{"git remote add", []string{"git", "remote", "add", "x", "url"}, false},
		{"git remote get-url", []string{"git", "remote", "get-url", "origin"}, true},
		{"git log", []string{"git", "log", "--oneline", "-5"}, true},
		{"git commit", []string{"git", "commit", "-m", "x"}, false},
		{"other binary", []string{"curl", "https://api.github.com"}, false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			err := CheckReadOnly(tt.cmd[0], tt.cmd[1:])
			if tt.ok && err != nil {
				t.Fatalf("refused: %v", err)
			}
			if !tt.ok && !errors.Is(err, ErrWriteRefused) {
				t.Fatalf("allowed a write: %v", err)
			}
		})
	}
}

type fakeRunner struct {
	calls   [][]string
	respond func(args []string) ([]byte, error)
}

func (f *fakeRunner) Run(_ context.Context, _ string, name string, args ...string) ([]byte, error) {
	f.calls = append(f.calls, append([]string{name}, args...))
	return f.respond(args)
}

func fixture(t *testing.T, name string) []byte {
	t.Helper()
	data, err := os.ReadFile(filepath.Join("testdata", name))
	if err != nil {
		t.Fatal(err)
	}
	return data
}

func TestOpenIssuesPaginatesAndProjects(t *testing.T) {
	p1, p2 := fixture(t, "page1.json"), fixture(t, "page2.json")
	f := &fakeRunner{respond: func(args []string) ([]byte, error) {
		for _, a := range args {
			if a == "after=CUR1" {
				return p2, nil
			}
		}
		return p1, nil
	}}
	issues, err := NewClient(f).OpenIssues(context.Background(), "example/repo", 100)
	if err != nil {
		t.Fatal(err)
	}
	if len(f.calls) != 2 || len(issues) != 2 {
		t.Fatalf("calls=%d issues=%d", len(f.calls), len(issues))
	}
	first := issues[0]
	if first.Author != "maint" || first.AuthorAssociation != "MEMBER" || len(first.Comments) != 1 || first.Labels[0] != "bug" {
		t.Fatalf("%+v", first)
	}
	if len(first.LinkedPRs) != 1 || first.LinkedPRs[0].Number != 99 || first.LinkedPRs[0].State != "OPEN" {
		t.Fatalf("linked PRs deduped wrong: %+v", first.LinkedPRs)
	}
	if issues[1].Author != "ghost" || issues[1].Assignees[0] != "a" {
		t.Fatalf("%+v", issues[1])
	}
}

func TestOpenIssuesErrors(t *testing.T) {
	f := &fakeRunner{respond: func([]string) ([]byte, error) {
		return []byte(`{"errors":[{"message":"Could not resolve to a Repository"}]}`), nil
	}}
	if _, err := NewClient(f).OpenIssues(context.Background(), "example/nope", 10); err == nil || !strings.Contains(err.Error(), "Could not resolve") {
		t.Fatalf("err=%v", err)
	}
	if _, err := NewClient(f).OpenIssues(context.Background(), "-x/y", 10); err == nil {
		t.Fatal("invalid upstream accepted")
	}
}

func TestClientRunnerIsGuarded(t *testing.T) {
	f := &fakeRunner{respond: func([]string) ([]byte, error) { return nil, nil }}
	c := NewClient(f)
	if _, err := c.runner.Run(context.Background(), "", "gh", "issue", "comment", "1", "-b", "x"); !errors.Is(err, ErrWriteRefused) {
		t.Fatalf("err=%v", err)
	}
	if len(f.calls) != 0 {
		t.Fatal("refused command reached the runner")
	}
}

func TestRepoHelpers(t *testing.T) {
	f := &fakeRunner{respond: func(args []string) ([]byte, error) {
		switch strings.Join(args, " ") {
		case "api user":
			return []byte(`{"login":"your-github-login","id":123,"name":"Your Name"}`), nil
		case "config --get user.email":
			return []byte("you@example.com\n"), nil
		case "api repos/example/demo/contents/.github?ref=main":
			return nil, errors.New("gh api: exit status 1: HTTP 404: Not Found")
		case "api -H Accept: application/vnd.github.raw repos/example/demo/contents/CONTRIBUTING.md?ref=main":
			return []byte("# Contributing"), nil
		case "api repos/example/demo/commits?per_page=2&sha=main":
			return []byte(`[{"commit":{"message":"fix: a\n\nbody"}},{"commit":{"message":"feat: b"}}]`), nil
		case "api repos/your-github-login/demo":
			return nil, errors.New("HTTP 404: Not Found (https://api.github.com/repos/your-github-login/demo)")
		}
		return nil, errors.New("unexpected " + strings.Join(args, " "))
	}}
	c := NewClient(f)
	ctx := context.Background()
	v, err := c.Viewer(ctx)
	if err != nil || v.NoreplyEmail() != "123+your-github-login@users.noreply.github.com" {
		t.Fatalf("viewer=%+v err=%v", v, err)
	}
	if got := c.GitConfig(ctx, "user.email"); got != "you@example.com" {
		t.Fatalf("git config=%q", got)
	}
	if got := c.GitConfig(ctx, "user.name"); got != "" {
		t.Fatalf("missing key=%q", got)
	}
	if entries, err := c.ListDir(ctx, "example/demo", ".github", "main"); err != nil || entries != nil {
		t.Fatalf("missing dir: %v %v", entries, err)
	}
	if text, err := c.ReadFile(ctx, "example/demo", "CONTRIBUTING.md", "main"); err != nil || text != "# Contributing" {
		t.Fatalf("read=%q err=%v", text, err)
	}
	if _, err := c.ReadFile(ctx, "example/demo", "../secret", "main"); err == nil {
		t.Fatal("path traversal accepted")
	}
	if subjects, err := c.RecentCommitSubjects(ctx, "example/demo", "main", 2); err != nil || strings.Join(subjects, "|") != "fix: a|feat: b" {
		t.Fatalf("subjects=%v err=%v", subjects, err)
	}
	if _, err := c.GetRepo(ctx, "your-github-login/demo"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("404 not mapped: %v", err)
	}
	for _, bad := range [][]string{{"config", "user.email", "x"}, {"config", "--global", "user.email", "x"}, {"config", "--get"}} {
		if err := CheckReadOnly("git", bad); !errors.Is(err, ErrWriteRefused) {
			t.Fatalf("git %v allowed", bad)
		}
	}
}
