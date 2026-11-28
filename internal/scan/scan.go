// Package scan turns open issues into candidates: hard filters exclude
// issues someone else owns or that are not implementable, and a score ranks
// the rest by profile paths, keywords and maintainer follow-ups.
package scan

import (
	"fmt"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/yintamaa/gh-assistant/internal/ghx"
	"github.com/yintamaa/gh-assistant/internal/profiles"
	"github.com/yintamaa/gh-assistant/internal/state"
)

// Candidate is one evaluated issue.
type Candidate struct {
	Repo       string    `json:"repo"`
	Number     int       `json:"number"`
	Title      string    `json:"title"`
	URL        string    `json:"url"`
	Author     string    `json:"author"`
	Maintainer bool      `json:"maintainerAuthored"`
	UpdatedAt  time.Time `json:"updatedAt"`
	Score      int       `json:"score"`
	// Reasons explain the score.
	Reasons []string `json:"reasons,omitempty"`
	// Excluded lists every hard filter that matched; empty means eligible.
	Excluded []string `json:"excluded,omitempty"`
	Notes    []string `json:"notes,omitempty"`
	Seen     bool     `json:"seen"`
}

// Eligible reports whether no hard filter matched.
func (c Candidate) Eligible() bool { return len(c.Excluded) == 0 }

// Options tune evaluation.
type Options struct {
	Now time.Time
	// Self is our GitHub login; our own claims are reported as such.
	Self string
	// Grace excludes issues younger than this, so a claim or linked PR
	// posted right after creation is seen before deciding.
	Grace time.Duration
}

var (
	// claimRe is deliberately broad: any comment that talks about claiming
	// or taking the issue counts, because a false "claimed" only skips an
	// issue while a missed claim duplicates someone's work.
	claimRe   = regexp.MustCompile(`(?i)\b(claim(?:ing|ed)?|take over|taking over|i'?ll take (?:this|it)|i'?m (?:working on|taking) (?:this|it))\b`)
	abandonRe = regexp.MustCompile(`(?im)^\s*abandon\s*:`)
	rfcTitle  = regexp.MustCompile(`(?i)^\s*(\[(rfc|design|discussion|proposal)\]|(rfc|design|proposal)\s*[:(\x{ff1a}])|\[rfc\]`)
	// Chinese keywords are written as escapes so the source stays ASCII:
	// \x{8ddf}\x{8e2a} "tracking", \x{6e05}\x{5355} "checklist",
	// \x{540e}\x{7eed} "follow-up", \x{7684} "of", \x{ff08} full-width "(".
	trackingRe = regexp.MustCompile(`(?i)\b(tracking|umbrella|checklist|inventory|meta)\b|\x{8ddf}\x{8e2a}|\x{6e05}\x{5355}`)
	// followRe detects maintainer follow-ups. The Chinese word for
	// "follow-up" also means "subsequent", so it only counts next to an issue
	// reference.
	followRe = regexp.MustCompile(`(?i)follow[- ]?up|#\d+\s*(\x{7684})?\s*\x{540e}\x{7eed}|\x{540e}\x{7eed}\s*[(\x{ff08}]?\s*#\d+`)
)

var rfcLabels = []string{"rfc", "design", "discussion", "proposal", "needs-design"}

var waitingLabels = []string{"needs-info", "needs more info", "needs-more-info", "need-info", "waiting-for-reporter", "awaiting-response", "awaiting-reply", "needs-repro", "needs reproduction"}

var closedOutLabels = []string{"wontfix", "won't fix", "duplicate", "invalid", "blocked", "on-hold"}

var bonusLabels = map[string]int{"good first issue": 2, "help wanted": 2}

func isMaintainer(association, login string, p profiles.Profile) bool {
	switch association {
	case "OWNER", "MEMBER", "COLLABORATOR":
		return true
	}
	for _, m := range p.Maintainers {
		if strings.EqualFold(m, login) {
			return true
		}
	}
	return false
}

// labelMatches accepts the label itself or a namespaced form such as
// "type/rfc", "kind: rfc" or "status:needs-info"; plain substrings like
// "ui-design" do not match.
func labelMatches(label string, list []string) bool {
	l := strings.ToLower(strings.TrimSpace(label))
	if i := strings.LastIndexAny(l, "/:"); i >= 0 {
		l = strings.TrimSpace(l[i+1:])
	}
	for _, want := range list {
		if l == want {
			return true
		}
	}
	return false
}

func ago(now, t time.Time) string {
	d := now.Sub(t)
	if d < time.Hour {
		return fmt.Sprintf("%dm ago", int(d.Minutes()))
	}
	if d < 48*time.Hour {
		return fmt.Sprintf("%dh ago", int(d.Hours()))
	}
	return fmt.Sprintf("%dd ago", int(d.Hours()/24))
}

// activeClaim finds the latest claim that was not abandoned by its author and
// the claimant's last activity on the issue.
func activeClaim(comments []ghx.Comment) (claim *ghx.Comment, lastActivity time.Time) {
	for i := range comments {
		c := comments[i]
		switch {
		case abandonRe.MatchString(c.Body):
			// An explicit Abandon: releases the claimant's claim even though
			// it usually mentions "claim" too.
			if claim != nil && strings.EqualFold(c.Author, claim.Author) {
				claim = nil
			}
		case claimRe.MatchString(c.Body):
			claim, lastActivity = &comments[i], c.CreatedAt
		case claim != nil && strings.EqualFold(c.Author, claim.Author):
			if c.CreatedAt.After(lastActivity) {
				lastActivity = c.CreatedAt
			}
		}
	}
	return claim, lastActivity
}

// Evaluate applies the hard filters and scoring to one issue.
func Evaluate(repo string, p profiles.Profile, is ghx.Issue, opt Options) Candidate {
	now := opt.Now
	if now.IsZero() {
		now = time.Now()
	}
	c := Candidate{Repo: repo, Number: is.Number, Title: is.Title, URL: is.URL, Author: is.Author, UpdatedAt: is.UpdatedAt}
	c.Maintainer = isMaintainer(is.AuthorAssociation, is.Author, p)

	// Hard filters.
	if opt.Grace > 0 && !is.CreatedAt.IsZero() && now.Sub(is.CreatedAt) < opt.Grace {
		c.Excluded = append(c.Excluded, fmt.Sprintf("created %s ago; waiting out the %s grace period", now.Sub(is.CreatedAt).Round(time.Second), opt.Grace))
	}
	if claim, last := activeClaim(is.Comments); claim != nil {
		verb := "claimed"
		if v := strings.ToLower(claimRe.FindStringSubmatch(claim.Body)[1]); strings.HasPrefix(v, "tak") {
			verb = "taken over"
		}
		who := "@" + claim.Author
		if opt.Self != "" && strings.EqualFold(claim.Author, opt.Self) {
			who = "you"
		}
		reason := fmt.Sprintf("%s by %s %s (last update %s)", verb, who, ago(now, claim.CreatedAt), ago(now, last))
		if h := p.Claim.StaleTakeoverHours; h > 0 && who != "you" && now.Sub(last) >= time.Duration(h)*time.Hour {
			reason += fmt.Sprintf("; stale for %dh+, a Take over: may be allowed", h)
		}
		c.Excluded = append(c.Excluded, reason)
	}
	var open, merged []string
	for _, pr := range is.LinkedPRs {
		sameRepo := pr.Repo == "" || strings.EqualFold(pr.Repo, p.Upstream)
		switch {
		case pr.State == "OPEN" && sameRepo:
			open = append(open, "#"+strconv.Itoa(pr.Number))
		case pr.State == "OPEN":
			c.Notes = append(c.Notes, fmt.Sprintf("open PR outside upstream references it: %s#%d", pr.Repo, pr.Number))
		case pr.State == "MERGED" && sameRepo:
			merged = append(merged, "#"+strconv.Itoa(pr.Number))
		}
	}
	if len(merged) > 0 {
		c.Excluded = append(c.Excluded, "linked merged PR "+strings.Join(merged, ", ")+" (probably fixed already)")
	}
	if len(open) > 0 {
		c.Excluded = append(c.Excluded, "linked open PR "+strings.Join(open, ", "))
	}
	if len(is.Assignees) > 0 {
		c.Excluded = append(c.Excluded, "assigned to "+strings.Join(is.Assignees, ", "))
	}
	rfc := rfcTitle.MatchString(is.Title)
	for _, l := range is.Labels {
		switch {
		case labelMatches(l, rfcLabels):
			rfc = true
		case labelMatches(l, waitingLabels):
			c.Excluded = append(c.Excluded, "waiting for reporter (label "+l+")")
		case labelMatches(l, closedOutLabels):
			c.Excluded = append(c.Excluded, "label "+l)
		}
	}
	if rfc {
		c.Excluded = append(c.Excluded, "RFC / design discussion")
	}
	if trackingRe.MatchString(is.Title) {
		c.Notes = append(c.Notes, "tracking/checklist issue: open a separate issue for one item before claiming it")
	}
	if is.CommentsTotal > len(is.Comments) {
		c.Notes = append(c.Notes, fmt.Sprintf("only the last %d of %d comments were checked for claims", len(is.Comments), is.CommentsTotal))
	}

	// Score.
	text := strings.ToLower(is.Title + "\n" + is.Body)
	for _, path := range p.Scan.Paths {
		if path != "" && strings.Contains(text, strings.ToLower(path)) {
			c.Score += 3
			c.Reasons = append(c.Reasons, "+3 mentions "+path)
		}
	}
	kw := 0
	var hits []string
	for _, k := range p.Scan.Keywords {
		re, err := regexp.Compile(`(?i)\b` + regexp.QuoteMeta(k) + `\b`)
		if err != nil || k == "" {
			continue
		}
		switch {
		case re.MatchString(is.Title):
			kw += 2
			hits = append(hits, k+"(title)")
		case re.MatchString(is.Body):
			kw++
			hits = append(hits, k)
		}
	}
	if kw > 6 {
		kw = 6
	}
	if kw > 0 {
		c.Score += kw
		c.Reasons = append(c.Reasons, fmt.Sprintf("+%d keywords %s", kw, strings.Join(hits, ",")))
	}
	if c.Maintainer {
		c.Score += 3
		c.Reasons = append(c.Reasons, "+3 opened by maintainer @"+is.Author)
		if followRe.MatchString(is.Title + "\n" + is.Body) {
			c.Score += 2
			c.Reasons = append(c.Reasons, "+2 maintainer follow-up")
		}
	}
	for _, l := range is.Labels {
		if b, ok := bonusLabels[strings.ToLower(l)]; ok {
			c.Score += b
			c.Reasons = append(c.Reasons, fmt.Sprintf("+%d label %s", b, l))
		}
	}
	if is.CommentsTotal > 15 {
		c.Score--
		c.Reasons = append(c.Reasons, fmt.Sprintf("-1 long discussion (%d comments)", is.CommentsTotal))
	}
	if len(is.Body) > 6000 {
		c.Score--
		c.Reasons = append(c.Reasons, "-1 large write-up, likely a big change")
	}
	return c
}

// Run evaluates issues, marks the ones already in seen, and sorts eligible
// candidates first by score, then newest.
func Run(repo string, p profiles.Profile, issues []ghx.Issue, seen state.Seen, opt Options) []Candidate {
	out := make([]Candidate, 0, len(issues))
	for _, is := range issues {
		c := Evaluate(repo, p, is, opt)
		if t, ok := seen.Issues[strconv.Itoa(is.Number)]; ok && t.Equal(is.UpdatedAt) {
			c.Seen = true
		}
		out = append(out, c)
	}
	sort.SliceStable(out, func(a, b int) bool {
		x, y := out[a], out[b]
		if x.Eligible() != y.Eligible() {
			return x.Eligible()
		}
		if x.Score != y.Score {
			return x.Score > y.Score
		}
		return x.Number > y.Number
	})
	return out
}

// MarkSeen records every candidate's current version.
func MarkSeen(seen *state.Seen, cands []Candidate) {
	if seen.Issues == nil {
		seen.Issues = map[string]time.Time{}
	}
	for _, c := range cands {
		seen.Issues[strconv.Itoa(c.Number)] = c.UpdatedAt
	}
}
