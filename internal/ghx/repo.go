package ghx

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"strconv"
	"strings"
)

// ErrNotFound is returned when the GitHub API answers 404.
var ErrNotFound = errors.New("not found")

func notFound(err error) bool {
	return err != nil && strings.Contains(err.Error(), "HTTP 404")
}

func (c *Client) getJSON(ctx context.Context, endpoint string, v any) error {
	data, err := c.runner.Run(ctx, "", "gh", "api", endpoint)
	if notFound(err) {
		return fmt.Errorf("%s: %w", endpoint, ErrNotFound)
	}
	if err != nil {
		return err
	}
	if err := json.Unmarshal(data, v); err != nil {
		return fmt.Errorf("decode %s: %w", endpoint, err)
	}
	return nil
}

// Viewer is the authenticated GitHub user.
type Viewer struct {
	Login string `json:"login"`
	ID    int64  `json:"id"`
	Name  string `json:"name"`
}

// NoreplyEmail is GitHub's private commit email for the viewer.
func (v Viewer) NoreplyEmail() string {
	if v.Login == "" || v.ID == 0 {
		return ""
	}
	return fmt.Sprintf("%d+%s@users.noreply.github.com", v.ID, v.Login)
}

// Viewer reads `gh api user`.
func (c *Client) Viewer(ctx context.Context) (Viewer, error) {
	var v Viewer
	err := c.getJSON(ctx, "user", &v)
	return v, err
}

// GitConfig reads one git config value; a missing key is "".
func (c *Client) GitConfig(ctx context.Context, key string) string {
	out, err := c.runner.Run(ctx, "", "git", "config", "--get", key)
	if err != nil {
		return ""
	}
	return strings.TrimSpace(string(out))
}

// Repo is the projection of GET /repos/{owner}/{name} that bind needs.
type Repo struct {
	FullName      string `json:"full_name"`
	DefaultBranch string `json:"default_branch"`
	Private       bool   `json:"private"`
	Fork          bool   `json:"fork"`
	Archived      bool   `json:"archived"`
	SSHURL        string `json:"ssh_url"`
	CloneURL      string `json:"clone_url"`
	Parent        *struct {
		FullName string `json:"full_name"`
	} `json:"parent"`
	Permissions *struct {
		Push  bool `json:"push"`
		Admin bool `json:"admin"`
	} `json:"permissions"`
	License *struct {
		SPDX string `json:"spdx_id"`
	} `json:"license"`
}

// GetRepo reads one repository.
func (c *Client) GetRepo(ctx context.Context, fullName string) (Repo, error) {
	owner, name, err := splitRepo(fullName)
	if err != nil {
		return Repo{}, err
	}
	var r Repo
	err = c.getJSON(ctx, "repos/"+owner+"/"+name, &r)
	return r, err
}

// Entry is one item of a directory listing.
type Entry struct {
	Name string `json:"name"`
	Path string `json:"path"`
	Type string `json:"type"` // "file" or "dir"
}

func contentsPath(fullName, path, ref string) (string, error) {
	owner, name, err := splitRepo(fullName)
	if err != nil {
		return "", err
	}
	if strings.Contains(path, "..") || strings.HasPrefix(path, "/") {
		return "", fmt.Errorf("invalid path %q", path)
	}
	ep := "repos/" + owner + "/" + name + "/contents"
	if path != "" {
		ep += "/" + path
	}
	if ref != "" {
		ep += "?ref=" + url.QueryEscape(ref)
	}
	return ep, nil
}

// ListDir lists a directory at ref ("" is the repository root). A missing
// directory is an empty listing.
func (c *Client) ListDir(ctx context.Context, fullName, path, ref string) ([]Entry, error) {
	ep, err := contentsPath(fullName, path, ref)
	if err != nil {
		return nil, err
	}
	var entries []Entry
	err = c.getJSON(ctx, ep, &entries)
	if errors.Is(err, ErrNotFound) {
		return nil, nil
	}
	return entries, err
}

// MaxFileBytes bounds a file read for bind.
const MaxFileBytes = 256 * 1024

// ReadFile returns a file's raw content at ref.
func (c *Client) ReadFile(ctx context.Context, fullName, path, ref string) (string, error) {
	ep, err := contentsPath(fullName, path, ref)
	if err != nil {
		return "", err
	}
	data, err := c.runner.Run(ctx, "", "gh", "api", "-H", "Accept: application/vnd.github.raw", ep)
	if notFound(err) {
		return "", fmt.Errorf("%s: %w", path, ErrNotFound)
	}
	if err != nil {
		return "", err
	}
	if len(data) > MaxFileBytes {
		data = data[:MaxFileBytes]
	}
	return string(data), nil
}

// RecentCommitSubjects returns the first line of the latest commit messages
// on ref.
func (c *Client) RecentCommitSubjects(ctx context.Context, fullName, ref string, n int) ([]string, error) {
	owner, name, err := splitRepo(fullName)
	if err != nil {
		return nil, err
	}
	ep := "repos/" + owner + "/" + name + "/commits?per_page=" + strconv.Itoa(n)
	if ref != "" {
		ep += "&sha=" + url.QueryEscape(ref)
	}
	var commits []struct {
		Commit struct {
			Message string `json:"message"`
		} `json:"commit"`
	}
	if err := c.getJSON(ctx, ep, &commits); err != nil {
		return nil, err
	}
	out := make([]string, 0, len(commits))
	for _, cm := range commits {
		subject, _, _ := strings.Cut(cm.Commit.Message, "\n")
		out = append(out, strings.TrimSpace(subject))
	}
	return out, nil
}
