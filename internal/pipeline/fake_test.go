package pipeline

import (
	"os"
	"testing"

	"github.com/yintamaa/gh-assistant/internal/testfake"
)

func TestMain(m *testing.M) {
	testfake.Dispatch()
	os.Exit(m.Run())
}

// Short names for the fake GitHub and agent state.
type (
	world       = testfake.World
	agentWorld  = testfake.AgentWorld
	fakeComment = testfake.Comment
	fakePR      = testfake.PR
	fakeCheck   = testfake.Check
)
