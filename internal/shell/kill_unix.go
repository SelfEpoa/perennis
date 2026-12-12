//go:build !windows

package shell

import (
	"os/exec"
	"syscall"
)

// prepareKill 让命令自成进程组。
//
// 为什么必须这样：exec.CommandContext 的超时只会 kill 直接子进程（shell），
// 而 `sleep 5` 是 shell 的**子进程**，杀父不杀子，管道还开着，
// cmd.Wait() 会一直等到子进程退出——用户看到的就是「超时了但界面卡住 5 秒」。
// 实测 `sh -lc "sleep 5"` 超时后仍然等满 5 秒才返回。
func prepareKill(cmd *exec.Cmd) {
	if cmd.SysProcAttr == nil {
		cmd.SysProcAttr = &syscall.SysProcAttr{}
	}
	cmd.SysProcAttr.Setpgid = true
}

// killTree 杀掉整个进程组（负号是「进程组」的意思）。
func killTree(cmd *exec.Cmd) {
	if cmd.Process == nil {
		return
	}
	pid := cmd.Process.Pid
	// 先温和地 SIGTERM，让 shell 有机会清理；再补一刀 SIGKILL。
	_ = syscall.Kill(-pid, syscall.SIGTERM)
	_ = syscall.Kill(-pid, syscall.SIGKILL)
	_ = cmd.Process.Kill()
}
