package scan

import (
	"fmt"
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
		{name: "claims", comment: "She claims it works on 1.2", created: now.Add(-time.Hour), excluded: "claimed by @x"},
		{name: "claimed", comment: "Already claimed in the other thread", created: now.Add(-time.Hour), excluded: "claimed by @x"},
		{name: "picking this up", comment: "Picking this up.", created: now.Add(-time.Hour), excluded: "claimed by @x"},
		{name: "pick this up", comment: "Happy to pick this up", created: now.Add(-time.Hour), excluded: "claimed by @x"},
		{name: "picked it up", comment: "I picked it up yesterday", created: now.Add(-time.Hour), excluded: "claimed by @x"},
		{name: "i will take this", comment: "I will take this", created: now.Add(-time.Hour), excluded: "claimed by @x"},
		{name: "i will pick up this", comment: "I will pick up this one", created: now.Add(-time.Hour), excluded: "claimed by @x"},
		{name: "i will work on this", comment: "I will work on this today", created: now.Add(-time.Hour), excluded: "claimed by @x"},
		{name: "curly apostrophe", comment: "I\u2019ll take this", created: now.Add(-time.Hour), excluded: "claimed by @x"},
		{name: "take over prefix", comment: "Take over: the claim went quiet", created: now.Add(-time.Hour), excluded: "taken over by @x"},
		{name: "chinese claim", comment: "\u6211\u6765\u8ba4\u9886\u8fd9\u4e2a", created: now.Add(-time.Hour), excluded: "claimed by @x"},
		{name: "chinese take over", comment: "\u6211\u63a5\u624b\u4e86", created: now.Add(-time.Hour), excluded: "taken over by @x"},
		{name: "unrelated comment", comment: "Same here on macOS.", created: now.Add(-time.Hour)},
		{name: "proclaim is not claim", comment: "The docs proclaim it is fixed; take a look at this", created: now.Add(-time.Hour)},
		{name: "pickup word", comment: "The pickup time in the log is wrong", created: now.Add(-time.Hour)},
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

func TestMaxAge(t *testing.T) {
	now := time.Date(2026, 11, 28, 12, 0, 0, 0, time.UTC)
	tests := []struct {
		name     string
		maxAge   int
		age      time.Duration
		newOnly  bool
		old      bool
		excluded string
	}{
		{name: "fresh", maxAge: 6, age: 5 * time.Hour},
		{name: "old in scan", maxAge: 6, age: 7 * time.Hour, old: true},
		{name: "old in watch", maxAge: 6, age: 7 * time.Hour, newOnly: true, old: true, excluded: "past the 6h max age"},
		{name: "days old in watch", maxAge: 6, age: 72 * time.Hour, newOnly: true, old: true, excluded: "created 3d ago"},
		{name: "fresh in watch", maxAge: 6, age: time.Hour, newOnly: true},
		{name: "disabled", maxAge: 0, age: 72 * time.Hour, newOnly: true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			p := testProfile()
			p.Scan.MaxAgeHours = tt.maxAge
			is := ghx.Issue{Number: 1, Title: "bug", CreatedAt: now.Add(-tt.age)}
			c := Evaluate("repo", p, is, Options{Now: now, NewOnly: tt.newOnly})
			got := strings.Join(c.Excluded, " | ")
			if c.Old != tt.old || tt.excluded == "" && got != "" || tt.excluded != "" && !strings.Contains(got, tt.excluded) {
				t.Fatalf("old=%v excluded=%q; want old=%v excluded %q", c.Old, got, tt.old, tt.excluded)
			}
		})
	}
}

func TestSkipScopes(t *testing.T) {
	skip := []string{"web", "ui", "Chat"}
	tests := []struct {
		title string
		skip  []string
		scope string // expected skipped scope; empty means eligible
	}{
		{title: "feat(web): dark mode toggle", skip: skip, scope: "web"},
		{title: "fix(server,web): stale session list", skip: skip, scope: "web"},
		{title: "feat(chat/inbox)!: unread badges", skip: skip, scope: "chat"},
		{title: "fix( UI ): spacing", skip: skip, scope: "UI"},
		{title: "Feat(WEB)\uff1a full-width colon", skip: skip, scope: "WEB"},
		{title: "fix(server): crash on reconnect", skip: skip},
		{title: "fix(webhook): retry", skip: skip},
		{title: "web: broken layout", skip: skip},
		{title: "Crash when opening chat (web)", skip: skip},
		{title: "feat(web): dark mode toggle"},
	}
	for _, tt := range tests {
		t.Run(tt.title, func(t *testing.T) {
			p := testProfile()
			p.Scan.SkipScopes = tt.skip
			c := Evaluate("repo", p, ghx.Issue{Number: 1, Title: tt.title}, Options{})
			got := strings.Join(c.Excluded, " | ")
			if tt.scope == "" && got != "" || tt.scope != "" && !strings.Contains(got, `scope "`+tt.scope+`" is in scan.skipScopes`) {
				t.Fatalf("excluded=%q want scope %q", got, tt.scope)
			}
		})
	}
}

func TestTrackingIssues(t *testing.T) {
	tests := []struct {
		title    string
		labels   []string
		excluded bool
		note     bool
	}{
		{title: "Tracking: provider parity", excluded: true},
		{title: "  tracking : provider parity", excluded: true},
		{title: "TRACKING\uff1a provider parity", excluded: true},
		{title: "[Tracking] provider parity", excluded: true},
		{title: "Provider parity", labels: []string{"tracking"}, excluded: true},
		{title: "Provider parity", labels: []string{"type/tracking"}, excluded: true},
		{title: "Umbrella for provider parity", note: true},
		{title: "Meta: provider parity", note: true},
		{title: "Provider parity", labels: []string{"issue-tracking-bug"}},
		{title: "Provider parity"},
	}
	for _, tt := range tests {
		t.Run(tt.title+strings.Join(tt.labels, ","), func(t *testing.T) {
			c := Evaluate("repo", testProfile(), ghx.Issue{Number: 1, Title: tt.title, Labels: tt.labels}, Options{})
			ex := strings.Join(c.Excluded, " | ")
			notes := strings.Join(c.Notes, " | ")
			if tt.excluded != strings.Contains(ex, "tracking issue: open a separate issue for one item") {
				t.Fatalf("excluded=%q want excluded=%v", ex, tt.excluded)
			}
			if tt.excluded && notes != "" || tt.note != strings.Contains(notes, "open a separate issue for one item") {
				t.Fatalf("notes=%q want note=%v", notes, tt.note)
			}
		})
	}
}

func TestBatches(t *testing.T) {
	base := time.Date(2026, 11, 28, 9, 0, 0, 0, time.UTC)
	type opened struct {
		author string
		after  time.Duration // since base
	}
	tests := []struct {
		name    string
		size    int
		minutes int
		issues  []opened
		want    map[int]int // issue index -> batch size
	}{
		{name: "three within minutes", size: 3, minutes: 15,
			issues: []opened{{"alice", 0}, {"alice", 4 * time.Minute}, {"alice", 9 * time.Minute}, {"bob", 5 * time.Minute}},
			want:   map[int]int{0: 3, 1: 3, 2: 3}},
		{name: "two is not a batch", size: 3, minutes: 15,
			issues: []opened{{"alice", 0}, {"alice", 4 * time.Minute}}},
		{name: "gap breaks the chain", size: 3, minutes: 15,
			issues: []opened{{"alice", 0}, {"alice", 10 * time.Minute}, {"alice", 30 * time.Minute}}},
		{name: "chain of four", size: 3, minutes: 15,
			issues: []opened{{"alice", 0}, {"alice", 14 * time.Minute}, {"alice", 28 * time.Minute}, {"alice", 42 * time.Minute}, {"alice", 5 * time.Hour}},
			want:   map[int]int{0: 4, 1: 4, 2: 4, 3: 4}},
		{name: "author case ignored, unsorted input", size: 3, minutes: 15,
			issues: []opened{{"Alice", 9 * time.Minute}, {"alice", 0}, {"ALICE", 4 * time.Minute}},
			want:   map[int]int{0: 3, 1: 3, 2: 3}},
		{name: "different authors", size: 3, minutes: 15,
			issues: []opened{{"alice", 0}, {"bob", time.Minute}, {"carol", 2 * time.Minute}}},
		{name: "disabled", size: 0, minutes: 15,
			issues: []opened{{"alice", 0}, {"alice", time.Minute}, {"alice", 2 * time.Minute}}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			p := testProfile()
			p.Scan.BatchSize, p.Scan.BatchMinutes = tt.size, tt.minutes
			var issues []ghx.Issue
			for i, o := range tt.issues {
				issues = append(issues, ghx.Issue{Number: 100 + i, Title: "bug", Author: o.author, CreatedAt: base.Add(o.after)})
			}
			cands := Run("repo", p, issues, state.Seen{}, Options{Now: base.Add(6 * time.Hour)})
			for _, c := range cands {
				i := c.Number - 100
				got := strings.Join(c.Excluded, " | ")
				n, ok := tt.want[i]
				want := fmt.Sprintf("part of a batch of %d by @%s (likely planned work)", n, tt.issues[i].author)
				if ok != (got != "") || ok && got != want {
					t.Fatalf("#%d excluded=%q want %q", c.Number, got, want)
				}
			}
		})
	}
}
