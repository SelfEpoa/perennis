package shell

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"
)

// 用假的探测环境跑各平台的分支：CI 在 Linux 上也要验证 Windows 逻辑。
func fakeWindows(files map[string]string) probeEnv {
	return probeEnv{
		goos: "windows",
		getenv: func(k string) string {
			if k == "ProgramFiles" {
				return `C:\Program Files`
			}
			if k == "SystemRoot" {
				return `C:\Windows`
			}
			if k == "ComSpec" {
				return `C:\Windows\System32\cmd.exe`
			}
			return ""
		},
		lookPath: func(name string) (string, error) {
			if p, ok := files[name]; ok {
				return p, nil
			}
			return "", errNotFound(name)
		},
		isFile: func(p string) bool { return files[p] != "" },
	}
}

type errNotFound string

func (e errNotFound) Error() string { return "not found: " + string(e) }

// TestCatalogPrefersPwshOnWindows 锁住用户要求的降级顺序：
// pwsh7 > Windows PowerShell 5.1 > cmd > git-bash。
func TestCatalogPrefersPwshOnWindows(t *testing.T) {
	pwsh := `C:\Program Files\PowerShell\7\pwsh.exe`
	env := fakeWindows(map[string]string{pwsh: pwsh})
	cat := catalogFor("", env)
	if cat.EffectiveID != IDPwsh {
		t.Fatalf("默认应选 pwsh，实际 %q", cat.EffectiveID)
	}
	if !cat.Choices[0].Available || cat.Choices[0].ID != IDPwsh {
		t.Fatalf("第一个目录项应是可用的 pwsh：%+v", cat.Choices[0])
	}

	// 没有 pwsh 时退到 5.1
	ps51 := `C:\Windows\System32\WindowsPowerShell\v1.0\powershell.exe`
	env2 := fakeWindows(map[string]string{ps51: ps51, `C:\Windows\System32\cmd.exe`: "x"})
	cat2 := catalogFor("", env2)
	if cat2.EffectiveID != IDPowerShell {
		t.Fatalf("没有 pwsh 时应退到 5.1，实际 %q", cat2.EffectiveID)
	}
}

// TestWindowsDegradeChain 用户要求：Windows 优先 pwsh7，其次依次降级。
// 这条用例把整条链按「装了什么」逐级验证一遍，避免只测了第一级就以为通。
func TestWindowsDegradeChain(t *testing.T) {
	pieces := map[string]string{
		"pwsh":   `C:\Program Files\PowerShell\7\pwsh.exe`,
		"ps51":   `C:\Windows\System32\WindowsPowerShell\v1.0\powershell.exe`,
		"cmd":    `C:\Windows\System32\cmd.exe`,
		"gitash": `C:\Program Files\Git\bin\bash.exe`,
	}
	cases := []struct {
		name string
		have []string
		want string
	}{
		{"全都有 → pwsh7", []string{"pwsh", "ps51", "cmd", "gitash"}, IDPwsh},
		{"只有 5.1 → PowerShell 5.1", []string{"ps51", "cmd", "gitash"}, IDPowerShell},
		{"只有 cmd → cmd", []string{"cmd", "gitash"}, IDCmd},
		{"只剩 Git Bash → Git Bash", []string{"gitash"}, IDGitBash},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			files := map[string]string{}
			for _, k := range c.have {
				files[pieces[k]] = "x"
			}
			cat := catalogFor("", fakeWindows(files))
			if cat.EffectiveID != c.want {
				t.Fatalf("应选 %q，实际 %q（choices=%+v）", c.want, cat.EffectiveID, cat.Choices)
			}
		})
	}
}

// TestFindWindowsPowerShellCoversSysWow64 32 位宿主下 5.1 可能在 SysWOW64。
func TestFindWindowsPowerShellCoversSysWow64(t *testing.T) {
	env := probeEnv{
		goos: "windows",
		getenv: func(k string) string {
			if k == "SystemRoot" {
				return `C:\Windows`
			}
			return ""
		},
		lookPath: func(string) (string, error) { return "", errors.New("not found") },
		isFile:   func(string) bool { return false },
		isExec: func(p string) bool {
			return p == `C:\Windows\SysWOW64\WindowsPowerShell\v1.0\powershell.exe`
		},
	}
	got, err := findWindowsPowerShell(env)
	if err != nil {
		t.Fatalf("应找到 SysWOW64 下的 5.1: %v", err)
	}
	if !strings.Contains(got, "SysWOW64") {
		t.Fatalf("解析结果不对：%q", got)
	}
}

// TestCatalogFallbackMarksUnavailable 配置了一个没装的 shell 时，要回退并标记 fallback。
func TestCatalogFallbackMarksUnavailable(t *testing.T) {
	cat := catalogFor(IDPwsh, fakeWindows(map[string]string{`C:\Windows\System32\cmd.exe`: "x"}))
	if cat.EffectiveID != IDCmd {
		t.Fatalf("应回退到 cmd，实际 %q", cat.EffectiveID)
	}
	if !cat.Fallback {
		t.Fatal("配置不可用时 Fallback 应为 true")
	}
}

// TestArgsForPwshKeepsUTF8AndExitCode 校验 PowerShell 脚本的关键成分。
// 少一样就会在真实机器上出「中文乱码」「退出码永远是 0」这类难查的问题。
func TestArgsForPwshKeepsUTF8AndExitCode(t *testing.T) {
	for _, id := range []string{IDPwsh, IDPowerShell} {
		args, err := Args("windows", id, "echo hi")
		if err != nil {
			t.Fatal(err)
		}
		joined := strings.Join(args, " ")
		for _, want := range []string{"-NoProfile", "-NonInteractive", "-Command",
			"UTF8Encoding", "LASTEXITCODE", "NativeCommandError"} {
			if !strings.Contains(joined, want) {
				t.Fatalf("%s 的调用参数缺少 %q：%v", id, want, args)
			}
		}
	}
}

// TestArgsCmdUsesUtf8Codepage cmd 必须切到 65001，否则中文输出是乱码。
func TestArgsCmdUsesUtf8Codepage(t *testing.T) {
	args, err := Args("windows", IDCmd, "dir")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(strings.Join(args, " "), "chcp 65001") {
		t.Fatalf("cmd 参数里没有切码页：%v", args)
	}
}

// TestArgsPosixUsesLoginShell bash/zsh/sh 都要走 -lc，
// 否则 nvm/homebrew 装的命令不在 PATH 上。
func TestArgsPosixUsesLoginShell(t *testing.T) {
	for _, id := range []string{IDBash, IDZsh, IDSh} {
		args, err := Args("linux", id, "echo hi")
		if err != nil {
			t.Fatal(err)
		}
		if len(args) != 2 || args[0] != "-lc" || args[1] != "echo hi" {
			t.Fatalf("%s 参数不对：%v", id, args)
		}
	}
}

// TestRunRealCommand 真正跑一条命令（本机 POSIX）。
func TestRunRealCommand(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("POSIX 命令在 Windows 上不通用")
	}
	res, err := Run(context.Background(), `printf 'hello'; printf 'oops' >&2; exit 3`, RunOptions{Timeout: 20 * time.Second})
	if err != nil {
		t.Fatalf("执行失败: %v", err)
	}
	if res.ExitCode != 3 {
		t.Fatalf("退出码应为 3，实际 %d（stderr=%q）", res.ExitCode, res.Stderr)
	}
	if !strings.Contains(res.Stdout, "hello") {
		t.Fatalf("stdout 丢了：%q", res.Stdout)
	}
	if !strings.Contains(res.Stderr, "oops") {
		t.Fatalf("stderr 丢了：%q", res.Stderr)
	}
	rendered := res.Render()
	for _, want := range []string{"hello", "oops", "exit=3"} {
		if !strings.Contains(rendered, want) {
			t.Fatalf("渲染结果缺少 %q：\n%s", want, rendered)
		}
	}
}

// TestRunTimeoutKillsCommand 超时必须终止进程并带回已产生的输出，而不是挂死。
func TestRunTimeoutKillsCommand(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("依赖 POSIX sleep")
	}
	start := time.Now()
	res, err := Run(context.Background(), "echo 开始; sleep 5; echo 不该出现", RunOptions{Timeout: 600 * time.Millisecond})
	if err != nil {
		t.Fatalf("执行失败: %v", err)
	}
	if !res.TimedOut {
		t.Fatalf("应标记超时：%+v", res)
	}
	if elapsed := time.Since(start); elapsed > 4*time.Second {
		t.Fatalf("超时没有真正杀死进程，用了 %v", elapsed)
	}
	if strings.Contains(res.Stdout, "不该出现") {
		t.Fatalf("超时后仍执行完了：%q", res.Stdout)
	}
}

// TestRunRejectsEmptyAndNul 空命令与 NUL 字节要早点拒绝。
func TestRunRejectsEmptyAndNul(t *testing.T) {
	if _, err := Run(context.Background(), "   ", RunOptions{}); err == nil {
		t.Fatal("空命令应报错")
	}
	if _, err := Run(context.Background(), "echo a\x00b", RunOptions{}); err == nil {
		t.Fatal("含 NUL 的命令应报错")
	}
}

// TestLimitedBufferTruncates 防止 `yes` 把内存吃满。
//
// 截断标记本身不再写进缓冲：Buffer 只负责「保住窗口内的字节」，
// 「哪一段被丢掉、全文在哪」由 Result.Render 统一交代（见下一个用例）。
func TestLimitedBufferTruncates(t *testing.T) {
	var b limitedBuffer
	b.limit = 8
	b.keep = keepHead
	for i := 0; i < 10; i++ {
		_, _ = b.Write([]byte("abcd"))
	}
	out := b.String()
	if len(out) > 8 {
		t.Fatalf("截断没生效，长度 %d", len(out))
	}
	if out != "abcdabcd" {
		t.Fatalf("留头的话应是前 8 字节：%q", out)
	}
	if !b.over || b.total != 40 {
		t.Fatalf("应记录溢出与总字节：over=%v total=%d", b.over, b.total)
	}

	// stderr 要留尾：失败时最有用的信息在最后一行。
	var e limitedBuffer
	e.limit = 8
	e.keep = keepTail
	for _, s := range []string{"aaa\n", "bbb\n", "ERROR: boom\n"} {
		_, _ = e.Write([]byte(s))
	}
	if !strings.HasSuffix(e.String(), "boom\n") {
		t.Fatalf("留尾的话应保住最后的报错：%q", e.String())
	}
	if e.total != 20 {
		t.Fatalf("总字节应统计全量（实际写入了 20 字节）：%d", e.total)
	}
}

// TestRunSpillsFullOutput 输出被截断时，全文必须落盘并在渲染里点名，
// 否则模型只能重跑命令（pi-desktop 的 spill 语义）。
func TestRunSpillsFullOutput(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("依赖 POSIX 的 seq")
	}
	spill := filepath.Join(t.TempDir(), "out.log")
	res, err := Run(context.Background(), "seq 1 5000", RunOptions{MaxBytes: 200, SpillPath: spill})
	if err != nil {
		t.Fatalf("执行失败: %v", err)
	}
	if !res.StdoutTrunc {
		t.Fatalf("应标记 stdout 截断：%+v", res)
	}
	if res.StdoutTotal <= 200 {
		t.Fatalf("应统计完整字节数：%d", res.StdoutTotal)
	}
	if res.SpillPath != spill {
		t.Fatalf("应记录落盘路径：%q", res.SpillPath)
	}
	body, err := os.ReadFile(spill)
	if err != nil {
		t.Fatalf("落盘文件读不到: %v", err)
	}
	if !strings.Contains(string(body), "5000") {
		t.Fatalf("落盘应是完整输出，末尾丢了：%q", string(body[len(body)-40:]))
	}
	rendered := res.Render()
	if !strings.Contains(rendered, "输出截断") || !strings.Contains(rendered, spill) {
		t.Fatalf("渲染应说明截断并给出全文路径：\n%s", rendered)
	}
}

// TestMergedEnvOverrides 额外环境变量要覆盖同名项，而不是重复追加。
func TestMergedEnvOverrides(t *testing.T) {
	t.Setenv("JARVIS_TEST_VAR", "old")
	env := mergedEnv([]string{"JARVIS_TEST_VAR=new"})
	count := 0
	for _, kv := range env {
		if strings.HasPrefix(kv, "JARVIS_TEST_VAR=") {
			count++
			if kv != "JARVIS_TEST_VAR=new" {
				t.Fatalf("没被覆盖：%q", kv)
			}
		}
	}
	if count != 1 {
		t.Fatalf("同名变量应只有一条，实际 %d", count)
	}
}

// TestUnixPrefersAsh 用户要求：macOS / Linux 优先 ash（走用户登录）。
// 没装 ash 的机器（多数发行版）要自然退到 bash → zsh → sh，而不是报错。
func TestUnixPrefersAsh(t *testing.T) {
	fake := func(files map[string]bool, paths map[string]string) probeEnv {
		return probeEnv{
			goos:   "linux",
			getenv: func(string) string { return "" },
			lookPath: func(name string) (string, error) {
				if p, ok := paths[name]; ok {
					return p, nil
				}
				return "", errNotFound(name)
			},
			isFile: func(p string) bool { return files[p] },
			isExec: func(p string) bool { return files[p] },
		}
	}

	// 只有 /bin/ash 与 /bin/sh：应选 ash。
	env := fake(map[string]bool{"/bin/ash": true, "/bin/sh": true}, nil)
	if cat := catalogFor("", env); cat.EffectiveID != IDAsh {
		t.Fatalf("有 ash 时应优先用 ash，实际 %q", cat.EffectiveID)
	}

	// 没有 ash，但有 bash：退到 bash。
	env2 := fake(map[string]bool{"/bin/bash": true}, nil)
	if cat := catalogFor("", env2); cat.EffectiveID != IDBash {
		t.Fatalf("没有 ash 时应退到 bash，实际 %q", cat.EffectiveID)
	}

	// 什么都没装：EffectiveID 为空，调用方会拿到 ErrNotFound。
	env3 := fake(nil, nil)
	cat := catalogFor("", env3)
	if cat.EffectiveID != "" {
		t.Fatalf("没有可用 shell 时应为空，实际 %q", cat.EffectiveID)
	}

	// 目录顺序必须体现降级：ash 在 bash 前。
	cat4 := catalogFor("", fake(map[string]bool{"/bin/bash": true}, nil))
	if cat4.Choices[0].ID != IDAsh {
		t.Fatalf("目录第一项应是 ash，实际 %q", cat4.Choices[0].ID)
	}
}

// Unix 检查权限位，Windows 检查可执行文件的扩展名。
func TestResolveRejectsNonExecutable(t *testing.T) {
	dir := t.TempDir()
	plain := filepath.Join(dir, "bash")
	if err := os.WriteFile(plain, []byte("not executable"), 0o644); err != nil {
		t.Fatal(err)
	}
	if isExecutable(plain) {
		t.Fatal("0644 的文件不应被当成可执行")
	}
	if runtime.GOOS == "windows" {
		exe := plain + ".EXE"
		if err := os.Rename(plain, exe); err != nil {
			t.Fatal(err)
		}
		if !isExecutable(exe) {
			t.Fatal("Windows 应识别大小写不同的 .exe 扩展名")
		}
		return
	}
	if err := os.Chmod(plain, 0o755); err != nil {
		t.Fatal(err)
	}
	if !isExecutable(plain) {
		t.Fatal("0755 的文件应当可执行")
	}
}

// TestGitBashResolvedFromGitExe Git Bash 不在 PATH 时，要能从 git.exe 反推安装目录。
func TestGitBashResolvedFromGitExe(t *testing.T) {
	root := `C:\Program Files\Git`
	env := probeEnv{
		goos: "windows",
		getenv: func(k string) string {
			if k == "ProgramFiles" {
				return `C:\Program Files`
			}
			return ""
		},
		lookPath: func(name string) (string, error) {
			if name == "git.exe" {
				return root + `\cmd\git.exe`, nil
			}
			return "", errNotFound(name)
		},
		isFile: func(p string) bool { return true },
		isExec: func(p string) bool { return true },
	}
	p, err := findGitBash(env)
	if err != nil {
		t.Fatalf("应从 git.exe 推出 Git Bash：%v", err)
	}
	if p != root+`\bin\bash.exe` {
		t.Fatalf("路径不对：%s", p)
	}
}

// TestGitBashExcludesWslLauncher System32\bash.exe 是 WSL 启动器，不能当 Git Bash。
func TestGitBashExcludesWslLauncher(t *testing.T) {
	env := probeEnv{
		goos:     "windows",
		getenv:   func(string) string { return "" },
		lookPath: func(name string) (string, error) { return `C:\Windows\System32\bash.exe`, nil },
		isFile:   func(string) bool { return false },
		isExec:   func(string) bool { return true },
	}
	if _, err := findGitBash(env); err == nil {
		t.Fatal("WSL 的 bash.exe 不应被当成 Git Bash")
	}
}

// TestBuildRejectsTooLongWindowsCommand 命令行超上限要报错，而不是被系统截断。
func TestBuildRejectsTooLongWindowsCommand(t *testing.T) {
	env := probeEnv{
		goos:     "windows",
		getenv:   func(string) string { return "" },
		lookPath: func(name string) (string, error) { return `C:\Windows\System32\cmd.exe`, nil },
		isFile:   func(string) bool { return false },
		isExec:   func(string) bool { return true },
	}
	long := strings.Repeat("x", MaxWindowsCommandLineUnits)
	if _, err := buildFor(env, IDCmd, long); err == nil {
		t.Fatal("超长命令应报错")
	}
}

// TestLoginPathIsNonEmptyWhenProbeable 登录 PATH 探针要真能拿到东西（否则
// nvm/homebrew 装的东西在 bash 里就是 command not found）。
func TestLoginPathIsNonEmptyWhenProbeable(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("Windows 不走登录 PATH 探针")
	}
	p := LoginPath()
	if p == "" {
		t.Skip("这台机器没有可探测的登录 shell")
	}
	if !strings.Contains(p, "/") {
		t.Fatalf("探到的 PATH 不像目录列表：%q", p)
	}
	// 必须真的被注入子进程环境。
	env := mergedEnv(nil)
	found := false
	for _, kv := range env {
		if strings.HasPrefix(kv, "PATH=") {
			found = true
			if !strings.Contains(kv, "/") {
				t.Fatalf("PATH 异常：%q", kv)
			}
		}
	}
	if !found {
		t.Fatal("环境里没有 PATH")
	}
}
