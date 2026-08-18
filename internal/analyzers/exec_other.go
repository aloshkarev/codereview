//go:build !unix

package analyzers

import "os/exec"

// Non-POSIX platforms keep CommandContext's default Cancel, which kills only
// the direct child. Helper processes may leak on timeout.
func configureProcessGroup(*exec.Cmd) {}
