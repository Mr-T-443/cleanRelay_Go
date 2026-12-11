//go:build !unix

package execx

import (
	"os/exec"
	"runtime"
	"strconv"
)

func configureCmdProcessGroup(_ *exec.Cmd) {}

func killProcessTree(cmd *exec.Cmd) {
	if cmd == nil || cmd.Process == nil {
		return
	}
	if runtime.GOOS == "windows" {
		_ = exec.Command("taskkill", "/PID", strconv.Itoa(cmd.Process.Pid), "/T", "/F").Start()
		return
	}
	_ = cmd.Process.Kill()
}
