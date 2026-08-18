//go:build unix

package analyzers

import (
	"fmt"
	"os"
	"os/exec"
	"syscall"
)

// Process-group kill is POSIX-specific: exec.CommandContext kills only the
// direct child, and a linter that spawns helpers would otherwise leak.
func configureProcessGroup(cmd *exec.Cmd) {
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	cmd.Cancel = func() error {
		if cmd.Process == nil {
			return os.ErrProcessDone
		}
		err := syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL)
		if err == nil {
			return nil
		}
		if err == syscall.ESRCH {
			return os.ErrProcessDone
		}
		return fmt.Errorf("kill process group %d: %w", cmd.Process.Pid, err)
	}
}
