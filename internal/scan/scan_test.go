package scan

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/yintamaa/gh-assistant/internal/ghx"
	"github.com/yintamaa/gh-assistant/internal/profiles"
	"github.com/yintamaa/gh-assistant/internal/state"
)

func loadFixture(t *testing.T) []ghx.Issue {
	t.Helper()
	data, err := os.ReadFile(filepath.Join("testdata", "issues.json"))
	if err != nil {
		t.Fatal(err)
	}
	issues, _, err := ghx.ParseIssuesPage(data)
	if err != nil {
		t.Fatal(err)
	}
	return issues
}

func testProfile() profiles.Profile {
	p := profiles.Defaults("repo", "example/repo")
	p.Claim = profiles.Claim{Mode: profiles.ClaimOptional, Template: profiles.DefaultClaimTemplate, StaleTakeoverHours: 24}
	p.Scan = profiles.Scan{Paths: []string{"src/"}, Keywords: []string{"codex", "worker"}}
	return p
}

func TestEvaluateFilters(t *testing.T) {
	now := time.Date(2026, 11, 28, 12, 0, 0, 0, time.UTC)
	byNumber := map[int]ghx.Issue{}
	for _, is := range loadFixture(t) {
		byNumber[is.Number] = is
	}
	tests := []struct {
		number    int
		eligible  bool
		excluded  string // substring expected in Excluded
		score     int    // checked when >= 0
		reason    string
		note      string
		notReason string
	}{
		{number: 101, eligible: true, score: 11, reason: "maintainer follow-up"},
		{number: 102, excluded: "claimed by @other 2h ago", score: -1, notReason: "stale"},
		{number: 103, excluded: "stale for 24h+", score: -1},
		{number: 104, eligible: true, score: 0},
		{number: 105, excluded: "taken over by @third", score: -1},
		{number: 106, excluded: "linked open PR #8", score: -1},
		{number: 107, excluded: "linked merged PR #9", score: -1},
		{number: 108, excluded: "assigned to dev", score: -1},
		{number: 109, excluded: "RFC", score: -1},
		{number: 110, excluded: "RFC", score: -1},
		{number: 111, excluded: "waiting for reporter", score: -1},
		{number: 112, excluded: "claimed by you", score: -1, notReason: "stale"},
		{number: 113, excluded: "claimed by @x", score: 1, reason: "good first issue", note: "last 1 of 80"},
		{number: 114, eligible: true, score: 3, note: "outside upstream references it: someone/repo#1", notReason: "follow-up"},
	}
	for _, tt := range tests {
		t.Run(byNumber[tt.number].Title, func(t *testing.T) {
			is, ok := byNumber[tt.number]
			if !ok {
				t.Fatalf("fixture lacks #%d", tt.number)
			}
			c := Evaluate("repo", testProfile(), is, Options{Now: now, Self: "me"})
			all := strings.Join(append(append(append([]string{}, c.Excluded...), c.Reasons...), c.Notes...), " | ")
			if c.Eligible() != tt.eligible {
				t.Fatalf("eligible=%v want %v: %s", c.Eligible(), tt.eligible, all)
			}
			if tt.excluded != "" && !strings.Contains(strings.Join(c.Excluded, " | "), tt.excluded) {
				t.Fatalf("excluded %q missing %q", c.Excluded, tt.excluded)
			}
			if tt.score >= 0 && c.Score != tt.score {
				t.Fatalf("score=%d want %d: %s", c.Score, tt.score, all)
			}
			if tt.reason != "" && !strings.Contains(all, tt.reason) {
				t.Fatalf("missing %q in %s", tt.reason, all)
			}
			if tt.note != "" && !strings.Contains(strings.Join(c.Notes, " "), tt.note) {
				t.Fatalf("notes %q missing %q", c.Notes, tt.note)
			}
			if tt.notReason != "" && strings.Contains(all, tt.notReason) {
				t.Fatalf("unexpected %q in %s", tt.notReason, all)
			}
		})
	}
}

func TestClaimWordsAndGrace(t *testing.T) {
	now := time.Date(2026, 11, 28, 12, 0, 0, 0, time.UTC)
	p := testProfile()
	tests := []struct {
		name     string
		comment  string
		created  time.Time
		excluded string
		abandon  string
	}{
		{name: "i'll take this", comment: "I'll take this one", created: now.Add(-time.Hour), excluded: "claimed by @x"},
		{name: "claiming", comment: "Claiming, PR soon.", created: now.Add(-time.Hour), excluded: "claimed by @x"},
		{name: "taking over", comment: "taking over since it went quiet", created: now.Add(-time.Hour), excluded: "taken over by @x"},
		{name: "unrelated comment", comment: "Same here on macOS.", created: now.Add(-time.Hour)},
		{name: "abandon mentioning claim", comment: "I'll take this", created: now.Add(-time.Hour), abandon: "Abandon: releasing my claim, no time"},
		{name: "grace period", comment: "", created: now.Add(-20 * time.Second), excluded: "grace period"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			is := ghx.Issue{Number: 1, Title: "bug", CreatedAt: tt.created}
			if tt.comment != "" {
				is.Comments = []ghx.Comment{{Author: "x", Body: tt.comment, CreatedAt: tt.created.Add(time.Second)}}
			}
			if tt.abandon != "" {
				is.Comments = append(is.Comments, ghx.Comment{Author: "x", Body: tt.abandon, CreatedAt: tt.created.Add(time.Minute)})
			}
			c := Evaluate("repo", p, is, Options{Now: now, Grace: time.Minute})
			got := strings.Join(c.Excluded, " | ")
			if tt.excluded == "" && got != "" || tt.excluded != "" && !strings.Contains(got, tt.excluded) {
				t.Fatalf("excluded=%q want %q", got, tt.excluded)
			}
		})
	}
}

func TestRunSortsAndMarksSeen(t *testing.T) {
	now := time.Date(2026, 11, 28, 12, 0, 0, 0, time.UTC)
	issues := loadFixture(t)
	seen := state.Seen{Repo: "repo", Issues: map[string]time.Time{
		"101": issues[0].UpdatedAt,   // same version: seen
		"104": time.Unix(0, 0).UTC(), // older version: not seen
	}}
	cands := Run("repo", testProfile(), issues, seen, Options{Now: now})
	if cands[0].Number != 101 || !cands[0].Seen {
		t.Fatalf("first=%+v", cands[0])
	}
	eligibleDone := false
	for _, c := range cands {
		if c.Number == 104 && c.Seen {
			t.Fatal("updated issue still marked seen")
		}
		if !c.Eligible() {
			eligibleDone = true
		} else if eligibleDone {
			t.Fatalf("eligible #%d sorted after excluded", c.Number)
		}
	}
	fresh := state.Seen{Repo: "repo"}
	MarkSeen(&fresh, cands)
	if len(fresh.Issues) != len(issues) {
		t.Fatalf("marked %d of %d", len(fresh.Issues), len(issues))
	}
}
