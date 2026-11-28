//go:build unix

package agents

import (
	"os/exec"
	"syscall"
)

// KillGroupOnCancel runs cmd in its own process group and kills the whole
// group when its context is cancelled or times out, so children of a shell
// or an agent cannot keep running and writing to the worktree.
func KillGroupOnCancel(cmd *exec.Cmd) {
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	cmd.Cancel = func() error {
		if cmd.Process == nil {
			return nil
		}
		return syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL)
	}
}
