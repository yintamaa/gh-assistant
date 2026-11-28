//go:build !unix

package agents

import "os/exec"

// KillGroupOnCancel is a no-op where process groups are not available; the
// context still kills the direct child.
func KillGroupOnCancel(cmd *exec.Cmd) {}
