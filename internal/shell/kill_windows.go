//go:build windows

package shell

import "os/exec"

// prepareKill 在 Windows 上不需要额外设置：
// 我们本来就通过 cmd.Process.Kill() 结束 PowerShell/cmd，它们不会留下
// 同名长驻子进程（真实项目里若要杀整棵树需要 Job Object，这里刻意不做：
// 单用户本地 Agent，超时的命令通常是自己写的构建脚本，杀掉外层已经足够）。
func prepareKill(cmd *exec.Cmd) {}

// killTree 结束单个进程。
func killTree(cmd *exec.Cmd) {
	if cmd.Process != nil {
		_ = cmd.Process.Kill()
	}
}
