package state

import (
	"crypto/sha256"
	"encoding/hex"
	"strings"
	"time"
)

// Gate kinds. The first three carry the exact text the stage will write,
// which a person may edit before approving; GateStage has no text.
const (
	GateIssueComment = "issue-comment" // claim comment
	GatePRCreate     = "pr-create"     // pull request title and body
	GatePRComment    = "pr-comment"    // babysit reply to review comments
	GateStage        = "stage"         // a stage without text of its own
)

// Gate is the confirm gate a job is waiting at, prepared before anyone is
// asked: what the stage will do and, for a write, the exact text. The stage
// writes this text, edited or not, once the gate is approved.
type Gate struct {
	Stage   string `json:"stage"`
	Kind    string `json:"kind"`
	Target  string `json:"target,omitempty"`
	Title   string `json:"title,omitempty"`
	Body    string `json:"body,omitempty"`
	Summary string `json:"summary"`
	// Risk is the job's risk level and its reasons when the gate was
	// prepared, shown before the summary.
	Risk string `json:"risk,omitempty"`
	// Context records what the text was prepared against (repository,
	// default branch, fork remote); a gate whose context changed is
	// prepared again, so an old approval cannot release a different write.
	Context string `json:"context,omitempty"`
	// Intent and Keys belong to a drafted babysit reply: the intent ID it is
	// posted under and the review comments it answers.
	Intent string   `json:"intent,omitempty"`
	Keys   []string `json:"keys,omitempty"`
	Edited bool     `json:"edited,omitempty"`
	// Locked text belongs to a write whose outcome is unknown (it may
	// already be on GitHub): it is read back first and cannot be edited.
	Locked     bool      `json:"locked,omitempty"`
	PreparedAt time.Time `json:"preparedAt"`
	// Approved is set, in memory only, for the run in which the gate was
	// approved.
	Approved bool `json:"-"`
}

// Editable reports whether the gate's text may be changed before approval.
func (g Gate) Editable() bool {
	return !g.Locked && (g.Kind == GateIssueComment || g.Kind == GatePRCreate || g.Kind == GatePRComment)
}

// Token identifies this exact version of the gate. An approval names the
// token it was given, so text that changed after it was shown is never
// approved by mistake.
func (g Gate) Token() string {
	h := sha256.New()
	locked := ""
	if g.Locked {
		locked = "locked"
	}
	for _, s := range []string{g.Stage, g.Kind, g.Target, g.Title, g.Body, g.Summary, g.Risk, g.Context, g.Intent, strings.Join(g.Keys, ","), locked, g.PreparedAt.UTC().Format(time.RFC3339Nano)} {
		h.Write([]byte(s))
		h.Write([]byte{0})
	}
	return hex.EncodeToString(h.Sum(nil))[:24]
}

// Describe is the text a person is asked to approve: the summary and, for a
// write, the text that will be written.
func (g Gate) Describe() string {
	var b strings.Builder
	if g.Risk != "" {
		b.WriteString("Risk: " + g.Risk + "\n")
	}
	b.WriteString(g.Summary)
	if g.Title != "" {
		b.WriteString("\n\nTitle: " + g.Title)
	}
	if g.Body != "" {
		b.WriteString("\n\n" + g.Body)
	}
	return b.String()
}

// PRSummary is what the last babysit pass saw on the pull request.
type PRSummary struct {
	State          string    `json:"state,omitempty"`
	Mergeable      string    `json:"mergeable,omitempty"`
	ReviewDecision string    `json:"reviewDecision,omitempty"`
	ChecksPassed   int       `json:"checksPassed"`
	ChecksFailed   int       `json:"checksFailed"`
	ChecksPending  int       `json:"checksPending"`
	ChecksRead     bool      `json:"checksRead,omitempty"`
	CheckedAt      time.Time `json:"checkedAt"`
}
