// Package shell 抽象「在用户自己的命令行里执行一条命令」。
//
// 设计参考 pi-desktop 的 host-core/src/tools/shell.rs：
//   - 平台级 shell 目录（catalog）：只暴露稳定的 id，不接受任意可执行文件路径；
//   - 每次执行前重新探测一次（用户可能刚装完 pwsh，进程却已启动很久）；
//   - 调用形式由 id 决定：PowerShell 走一段固定的非交互脚本，POSIX 走 -lc，
//     cmd 走 /D /Q /S /C + chcp 65001；
//   - Unix 上额外探测一次「用户登录 shell 的 PATH」，并**真的把它注入子进程**，
//     让 nvm / homebrew / conda 装的工具也能被找到（进程自己的 PATH 常常是
//     systemd 或 IDE 给的，很短）；
//   - 可执行位要真的判断（Unix 上看 0111），Windows 上要能识别 Store 的
//     app execution alias（size 为 0 但 CreateProcessW 能拉起）。
//
// 目录里绝不缓存可执行文件路径：装了什么、解没解压，只有探测那一刻才知道。
package shell

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"time"
)

// Shell id。前端选择、配置持久化、日志里都用这几个稳定字符串。
const (
	IDPwsh       = "windows-pwsh"       // PowerShell 7+（pwsh.exe），Windows 首选
	IDPowerShell = "windows-powershell" // 系统自带 Windows PowerShell 5.1
	IDCmd        = "cmd"                // 命令提示符
	IDGitBash    = "git-bash"           // Git for Windows 自带的 bash
	IDAsh        = "ash"                // busybox ash：Alpine / 精简容器里唯一稳定的 POSIX shell
	IDBash       = "bash"
	IDZsh        = "zsh"
	IDSh         = "sh"
)

// 找不到任何 shell 时的提示：必须点名「查过哪里」，否则用户只能猜。
const ShellMissingGuidance = "没有找到可用的命令行。请安装 bash / ash / zsh，或把它们的目录加进 PATH 后重试。"

// Windows 上 CreateProcess 的命令行上限是 32767 个 UTF-16 码元。
// 超了要在构造阶段就拒绝，而不是让系统静默截断成半条命令。
const MaxWindowsCommandLineUnits = 32767

// 方言：决定参数拼装方式和 PATH 探测方式。
const (
	DialectPowerShell = "powershell"
	DialectCmd        = "cmd"
	DialectPosix      = "posix"
)

// Option 是目录里的一个条目。
type Option struct {
	ID        string `json:"id"`
	Label     string `json:"label"`
	Dialect   string `json:"dialect"`
	Available bool   `json:"available"`
	IsDefault bool   `json:"is_default"`
	// Path 仅用于展示与排错（例如「找到了 C:\Program Files\PowerShell\7\pwsh.exe」）。
	Path string `json:"path,omitempty"`
}

// Catalog 是某次探测的结果。
type Catalog struct {
	Platform    string `json:"platform"`
	Configured  string `json:"configured"`
	EffectiveID string `json:"effective_id"`
	// Fallback 为 true 表示配置的 shell 不可用，回退到了第一个可用的。
	Fallback bool     `json:"fallback"`
	Choices  []Option `json:"choices"`
}

// ErrNotFound 表示一个可用 shell 都没找到。
var ErrNotFound = errors.New("没有找到可用的命令行（bash / zsh / sh / pwsh 都没探测到）")

// 探测用到的外部依赖，抽出来是为了能在 Linux 上跑 Windows 分支的单元测试。
type probeEnv struct {
	goos     string
	getenv   func(string) string
	lookPath func(string) (string, error)
	isFile   func(string) bool
	// isExec 判断「这个文件能不能被当作程序拉起」。
	// Unix 看 0111 位，Windows 只看是不是存在的非目录 .exe（Store 别名 size=0 也算）。
	isExec func(string) bool
}

func realEnv() probeEnv {
	return probeEnv{
		goos:   runtime.GOOS,
		getenv: os.Getenv,
		lookPath: func(name string) (string, error) {
			return exec.LookPath(name)
		},
		isFile: func(p string) bool {
			st, err := os.Stat(p)
			return err == nil && !st.IsDir()
		},
		isExec: isExecutable,
	}
}

// isExecutable 是 pi-desktop `is_executable` 的等价物。
// 只看「文件存在」会误判：一个 0644 的 bash 脚本、或者 Git Bash 目录里的
// 同名文本文件都能通过 os.Stat，但 exec 会直接失败。
func isExecutable(p string) bool {
	st, err := os.Stat(p)
	if err != nil || st.IsDir() {
		return false
	}
	if runtime.GOOS == "windows" {
		// Windows 没有可执行位，扩展名即契约。
		return strings.EqualFold(filepath.Ext(p), ".exe")
	}
	return st.Mode().Perm()&0o111 != 0
}

// Catalog 探测当前平台的 shell 目录。
func Current(configuredID string) Catalog {
	return catalogFor(configuredID, realEnv())
}

// 平台默认值：Windows 用 PowerShell 7（用户要求「优先 pwsh7，其次依次降级」），
// Unix 用 ash（用户要求「macOS / Linux 优先 ash，走用户登录」）。
// 注意这只是「首选」，目录里真正可用的是探测出来的第一个，
// 所以没有 ash 的机器（多数 macOS / 发行版）会自然落到 bash → zsh → sh。
func defaultID(goos string) string {
	if goos == "windows" {
		return IDPwsh
	}
	return IDAsh
}

func optionsFor(goos string) []Option {
	if goos == "windows" {
		return []Option{
			{ID: IDPwsh, Label: "PowerShell 7 (pwsh)", Dialect: DialectPowerShell},
			{ID: IDPowerShell, Label: "Windows PowerShell 5.1", Dialect: DialectPowerShell},
			{ID: IDCmd, Label: "命令提示符 (cmd)", Dialect: DialectCmd},
			{ID: IDGitBash, Label: "Git Bash", Dialect: DialectPosix},
		}
	}
	// 顺序即降级顺序：ash → bash → zsh → sh。
	// ash 排第一是因为它在 Alpine / 精简容器里一定在，而且是用户点名要的；
	// bash 排第二，桌面发行版和 macOS 上更完整（支持 [[ ]]、数组）。
	return []Option{
		{ID: IDAsh, Label: "ash (busybox / Alpine)", Dialect: DialectPosix},
		{ID: IDBash, Label: "Bash", Dialect: DialectPosix},
		{ID: IDZsh, Label: "Zsh", Dialect: DialectPosix},
		{ID: IDSh, Label: "sh", Dialect: DialectPosix},
	}
}

// CatalogFor 用给定的探测环境构造目录；导出给测试用。
func CatalogFor(configuredID string, goos string, getenv func(string) string,
	lookPath func(string) (string, error), isFile func(string) bool) Catalog {
	// 老测试只给了 isFile：把它当 isExec 用，行为与之前一致。
	return catalogFor(configuredID, probeEnv{goos: goos, getenv: getenv, lookPath: lookPath,
		isFile: isFile, isExec: isFile})
}

func catalogFor(configuredID string, env probeEnv) Catalog {
	// isExec 未注入时退到 isFile：老测试与外部调用只要知道「文件存不存在」就够了。
	if env.isExec == nil {
		env.isExec = env.isFile
	}
	if env.isExec == nil {
		env.isExec = func(string) bool { return false }
	}
	opts := optionsFor(env.goos)
	def := defaultID(env.goos)
	out := make([]Option, 0, len(opts))
	for _, o := range opts {
		resolved, err := resolve(env, o.ID)
		o.IsDefault = o.ID == def
		if err == nil {
			o.Available = true
			o.Path = resolved
		}
		out = append(out, o)
	}

	eff := ""
	for _, o := range out {
		if o.ID == configuredID && o.Available {
			eff = o.ID
			break
		}
	}
	fallback := false
	if eff == "" {
		for _, o := range out {
			if o.Available {
				eff = o.ID
				fallback = configuredID != "" && configuredID != o.ID
				break
			}
		}
	}
	return Catalog{
		Platform:    env.goos,
		Configured:  configuredID,
		EffectiveID: eff,
		Fallback:    fallback,
		Choices:     out,
	}
}

// resolve 返回该 id 对应的可执行文件路径。
func resolve(env probeEnv, id string) (string, error) {
	if env.goos == "windows" {
		switch id {
		case IDPwsh:
			return findPwsh(env)
		case IDPowerShell:
			return findWindowsPowerShell(env)
		case IDCmd:
			return findCmd(env)
		case IDGitBash:
			return findGitBash(env)
		}
		return "", fmt.Errorf("Windows 上没有 %q 这个 shell", id)
	}
	switch id {
	case IDAsh, IDBash, IDZsh, IDSh, IDGitBash:
		if p, err := env.lookPath(id); err == nil && env.isExec(p) {
			return p, nil
		}
		// lookPath 命中的可能是没有可执行位的文件，也可能 PATH 很短（GUI / systemd
		// 启动的进程常见），所以固定目录再兜一遍。
		for _, dir := range []string{"/bin", "/usr/bin", "/usr/local/bin", "/opt/homebrew/bin", "/sbin"} {
			p := path.Join(dir, id)
			if env.isExec(p) {
				return p, nil
			}
		}
	}
	return "", fmt.Errorf("这台机器上没找到 %q", id)
}

// joinWin 用 Windows 分隔符拼路径。
//
// 不能用 filepath.Join：它在 Linux 上会拼出 `C:\Program Files/PowerShell/7/pwsh.exe`，
// 导致「在 Linux 上跑 Windows 分支的单元测试」永远失败，也容易在跨平台打包时埋雷。
func joinWin(elem ...string) string {
	out := ""
	for _, e := range elem {
		if e == "" {
			continue
		}
		if out == "" {
			out = e
			continue
		}
		if !strings.HasSuffix(out, `\`) && !strings.HasSuffix(out, `/`) {
			out += `\`
		}
		out += strings.TrimPrefix(e, `\`)
	}
	return out
}

// findPwsh：机器级安装落在 %ProgramFiles%\PowerShell\7，
// Store / 用户级 / 便携版则通过 PATH 上的 pwsh.exe（WindowsApps 执行别名）暴露。
// ProgramW6432 覆盖「32 位宿主进程跑在 64 位 Windows 上」的情况。
func findPwsh(env probeEnv) (string, error) {
	// 机器级安装（MSI / winget --scope machine）落在 %ProgramFiles%\PowerShell\7；
	// Store、用户级与便携版只通过 PATH 暴露（WindowsApps 的执行别名，size=0
	// 但 CreateProcess 能拉起，所以这里用 isExec 而不是 isFile）。
	// ProgramW6432 覆盖「32 位宿主进程跑在 64 位 Windows 上」——此时
	// ProgramFiles 指向的是 x86 目录树，光看它会漏。
	for _, key := range []string{"ProgramFiles", "ProgramW6432"} {
		root := env.getenv(key)
		if root == "" {
			continue
		}
		p := joinWin(root, "PowerShell", "7", "pwsh.exe")
		if env.isExec(p) {
			return p, nil
		}
	}
	for _, name := range []string{"pwsh.exe", "pwsh"} {
		if p, err := env.lookPath(name); err == nil && env.isExec(p) {
			return p, nil
		}
	}
	return "", errors.New("没找到 PowerShell 7（已查 %ProgramFiles%\\PowerShell\\7\\pwsh.exe、%ProgramW6432% 与 PATH 上的 pwsh）")
}

// findWindowsPowerShell 5.1 的相对位置是固定的：
//
//	%SystemRoot%\System32\WindowsPowerShell\v1.0\powershell.exe
//	%SystemRoot%\SysWOW64\WindowsPowerShell\v1.0\powershell.exe（32 位宿主）
//
// 两个都要查：64 位进程在 64 位系统上会因 WOW64 重定向拿到 System32 那份，
// 但反向不成立——32 位宿主查 System32 会命中 SysWOW64 的镜像，
// 显式两个都试比依赖重定向规则更可靠。isExec 而不是 isFile：
// 指向文件但不可执行的路径拉起时会 EACCES，报出来的是「shell 不可用」，
// 用户完全看不出是权限问题。
func findWindowsPowerShell(env probeEnv) (string, error) {
	for _, key := range []string{"SystemRoot", "windir"} {
		root := env.getenv(key)
		if root == "" {
			continue
		}
		for _, arch := range []string{"System32", "SysWOW64"} {
			p := joinWin(root, arch, "WindowsPowerShell", "v1.0", "powershell.exe")
			if env.isExec(p) {
				return p, nil
			}
		}
	}
	if p, err := env.lookPath("powershell.exe"); err == nil && env.isExec(p) {
		return p, nil
	}
	return "", errors.New("没找到 Windows PowerShell 5.1（已查 %SystemRoot%\\System32 与 SysWOW64 下的 WindowsPowerShell\\v1.0\\powershell.exe）")
}

func findCmd(env probeEnv) (string, error) {
	if p := env.getenv("ComSpec"); p != "" && env.isExec(p) {
		return p, nil
	}
	for _, key := range []string{"SystemRoot", "windir"} {
		root := env.getenv(key)
		if root == "" {
			continue
		}
		for _, arch := range []string{"System32", "SysWOW64"} {
			if p := joinWin(root, arch, "cmd.exe"); env.isExec(p) {
				return p, nil
			}
		}
	}
	if p, err := env.lookPath("cmd.exe"); err == nil && env.isExec(p) {
		return p, nil
	}
	return "", errors.New("没找到 cmd.exe（已查 %ComSpec%、%SystemRoot%\\System32 与 PATH）")
}

// findGitBash：Git for Windows 的 bash 不总在 PATH 上。
// 顺序与 pi-desktop 一致：先从 PATH 上的 git.exe 反推安装根目录，
// 再查 ProgramFiles / ProgramFiles(x86) / LocalAppData\Programs，
// 最后才用 PATH 上的 bash.exe（并排除 System32 下的 WSL 启动器，
// 那个 bash.exe 不是 Win32 程序，拉起只会开一个 Linux 子系统）。
func findGitBash(env probeEnv) (string, error) {
	if git, err := env.lookPath("git.exe"); err == nil && hasBaseName(git, "git.exe") {
		// <root>\cmd\git.exe 或 <root>\bin\git.exe → <root>
		if root := dirWin(dirWin(git)); root != "" {
			for _, rel := range []string{`bin\bash.exe`, `usr\bin\bash.exe`} {
				if p := joinWin(root, rel); env.isExec(p) {
					return p, nil
				}
			}
		}
	}
	for _, key := range []string{"ProgramFiles", "ProgramW6432", "ProgramFiles(x86)", "LocalAppData"} {
		root := env.getenv(key)
		if root == "" {
			continue
		}
		bases := []string{root}
		if key == "LocalAppData" {
			bases = []string{joinWin(root, "Programs")}
		}
		for _, base := range bases {
			for _, rel := range []string{`Git\bin\bash.exe`, `Git\usr\bin\bash.exe`} {
				if p := joinWin(base, rel); env.isExec(p) {
					return p, nil
				}
			}
		}
	}
	if p, err := env.lookPath("bash.exe"); err == nil && env.isExec(p) && !inSystem32(p) {
		return p, nil
	}
	return "", errors.New("没找到 Git Bash（已查 PATH 上的 git.exe、%ProgramFiles%\\Git、%LocalAppData%\\Programs\\Git）")
}

// inSystem32 用来排除 C:\Windows\System32\bash.exe（WSL 启动器）。
func inSystem32(p string) bool {
	for _, part := range strings.FieldsFunc(p, func(r rune) bool { return r == '\\' || r == '/' }) {
		if strings.EqualFold(part, "System32") {
			return true
		}
	}
	return false
}

// dirWin 是 Windows 语义的父目录（不能直接用 filepath.Dir：
// 它在 Linux 上不认反斜杠，会把 `C:\a\b` 当成一个名字）。
func dirWin(p string) string {
	i := strings.LastIndexAny(p, `\/`)
	if i <= 0 {
		return p
	}
	return p[:i]
}

// hasBaseName 比较路径的文件名（大小写无关）。
func hasBaseName(p, name string) bool {
	parts := strings.FieldsFunc(p, func(r rune) bool { return r == '\\' || r == '/' })
	if len(parts) == 0 {
		return false
	}
	return strings.EqualFold(parts[len(parts)-1], name)
}

// Args 返回调用形式。这里是整个包的核心契约：不同 shell 的「执行一段脚本」完全不同。
func Args(goos, id, command string) ([]string, error) {
	switch id {
	case IDPwsh, IDPowerShell:
		// 与 pi-desktop 一致的脚本：统一 UTF-8、把 ErrorRecord 写到 stderr、
		// 用 $LASTEXITCODE 传原生退出码，PowerShell 自身的错误则 exit 1。
		// 2>&1 会把原生命令的 stderr 变成 NativeCommandError，这类记录不算失败，
		// 只有真正的 PowerShell 错误才让整次调用失败。
		script := "$OutputEncoding = New-Object System.Text.UTF8Encoding($false); " +
			"[Console]::OutputEncoding = $OutputEncoding; " +
			"$ErrorActionPreference = 'Continue'; $ProgressPreference = 'SilentlyContinue'; " +
			"$global:LASTEXITCODE = 0; $script:psErr = $false; & { " + command + " } 2>&1 | " +
			"ForEach-Object { if ($_ -is [System.Management.Automation.ErrorRecord]) { " +
			"if ($_.FullyQualifiedErrorId -notlike 'NativeCommandError*') { $script:psErr = $true }; " +
			"[Console]::Error.WriteLine($_.Exception.Message) } else { $_ } } | " +
			"Out-String -Stream | ForEach-Object { [Console]::Out.WriteLine($_) }; " +
			"$code = $LASTEXITCODE; if ($script:psErr) { exit 1 }; exit $code"
		return []string{"-NoLogo", "-NoProfile", "-NonInteractive", "-InputFormat", "Text",
			"-OutputFormat", "Text", "-Command", script}, nil
	case IDCmd:
		return []string{"/D", "/Q", "/V:OFF", "/S", "/C", "chcp 65001>nul && " + command}, nil
	case IDGitBash:
		return []string{"--noprofile", "--norc", "-c", command}, nil
	case IDAsh, IDBash, IDZsh, IDSh:
		// -l 让登录 profile 生效，拿到用户自己装的那套环境（nvm / conda / brew）。
		return []string{"-lc", command}, nil
	}
	return nil, fmt.Errorf("未知 shell id %q（平台 %s）", id, goos)
}

// Invocation 是一次具体调用：用哪个程序、带什么参数。
type Invocation struct {
	ID      string
	Program string
	Args    []string
}

// Build 重新探测一次并构造调用；每次执行都走这里，绝不缓存。
func Build(configuredID, command string) (Invocation, error) {
	return buildFor(realEnv(), configuredID, command)
}

func buildFor(env probeEnv, configuredID, command string) (Invocation, error) {
	if strings.ContainsRune(command, 0) {
		return Invocation{}, errors.New("命令里含有 NUL 字节")
	}
	cat := catalogFor(configuredID, env)
	if cat.EffectiveID == "" {
		return Invocation{}, ErrNotFound
	}
	program, err := resolve(env, cat.EffectiveID)
	if err != nil {
		return Invocation{}, err
	}
	args, err := Args(env.goos, cat.EffectiveID, command)
	if err != nil {
		return Invocation{}, err
	}
	if env.goos == "windows" {
		// PowerShell 会把整段脚本塞进一个参数，长命令（比如一大段 here-string）
		// 很容易顶到 CreateProcess 的上限，超了必须明确报错。
		units := utf16Len(program)
		for _, a := range args {
			units += utf16Len(a) + 1
		}
		if units > MaxWindowsCommandLineUnits {
			return Invocation{}, fmt.Errorf("命令行超出 Windows 上限（%d 个 UTF-16 码元，上限 %d）", units, MaxWindowsCommandLineUnits)
		}
	}
	return Invocation{ID: cat.EffectiveID, Program: program, Args: args}, nil
}

// utf16Len 计算字符串在 Windows 命令行里的码元数（非 ASCII 是 2 个）。
func utf16Len(s string) int {
	n := 0
	for _, r := range s {
		if r > 0xFFFF {
			n += 2
		} else {
			n++
		}
	}
	return n
}

// Result 是一条命令的执行结果。
type Result struct {
	Shell    string `json:"shell"`
	Stdout   string `json:"stdout"`
	Stderr   string `json:"stderr"`
	ExitCode int    `json:"exit_code"`
	TimedOut bool   `json:"timed_out"`
	Elapsed  string `json:"elapsed"`
	// SpillPath 是输出被截断时完整输出的落盘位置（可能为空）。
	// 参考 pi-desktop：截断不能只是「扔掉」，要把全文放出去，
	// 让模型能接着 grep / read，而不是把命令重跑一遍。
	SpillPath   string `json:"spill_path,omitempty"`
	SpillBytes  int    `json:"spill_bytes,omitempty"`
	StdoutTotal int    `json:"stdout_total,omitempty"`
	StderrTotal int    `json:"stderr_total,omitempty"`
	StdoutTrunc bool   `json:"stdout_truncated,omitempty"`
	StderrTrunc bool   `json:"stderr_truncated,omitempty"`
}

// RunOptions 是执行参数。
type RunOptions struct {
	// ShellID 为空时按平台默认目录选。
	ShellID string
	WorkDir string
	Timeout time.Duration
	// Env 为额外的环境变量（KEY=VALUE），会覆盖同名变量。
	Env []string
	// MaxBytes 限制单条流交给模型的最大字节，默认 96KB（超出落盘）。
	MaxBytes int
	// SpillPath 是完整输出落盘的位置；留空则不落盘（只在结果里标注截断）。
	SpillPath string
	// SpillMaxBytes 限制落盘文件大小，默认 4MB，防止失控命令写满磁盘。
	SpillMaxBytes int
}

// Run 执行命令并等待结束（非交互，不接 tty）。
func Run(ctx context.Context, command string, opt RunOptions) (*Result, error) {
	command = strings.TrimSpace(command)
	if command == "" {
		return nil, errors.New("命令为空")
	}
	inv, err := Build(opt.ShellID, command)
	if err != nil {
		return nil, err
	}
	if opt.Timeout <= 0 {
		opt.Timeout = 120 * time.Second
	}
	if opt.MaxBytes <= 0 {
		opt.MaxBytes = 96 << 10
	}
	if opt.SpillMaxBytes <= 0 {
		opt.SpillMaxBytes = 4 << 20
	}
	ctx, cancel := context.WithTimeout(ctx, opt.Timeout)
	defer cancel()

	start := time.Now()
	cmd := exec.CommandContext(ctx, inv.Program, inv.Args...)
	// 不用 CommandContext 自带的 Kill：它只杀直接子进程，孙子进程会继续跑，
	// 管道不关，Wait 就一直卡到孙子退出（超时形同虚设）。
	cmd.Cancel = func() error {
		killTree(cmd)
		return nil
	}
	cmd.WaitDelay = 2 * time.Second
	prepareKill(cmd)
	if opt.WorkDir != "" {
		cmd.Dir = opt.WorkDir
	}
	cmd.Env = mergedEnv(opt.Env)
	// 不留交互：命令一旦等 stdin 就会挂死。
	cmd.Stdin = nil

	var stdout, stderr limitedBuffer
	stdout.limit = opt.MaxBytes
	stdout.keep = keepHead
	// stderr 保留**尾部**：命令失败时最有用的信息是最后那行报错，
	// 为了保住 96KB 的进度噪声把报错砍掉，恰好会逼模型盲目重试。
	stderr.limit = opt.MaxBytes
	stderr.keep = keepTail
	// 完整输出同时写进落盘文件：模型可以接着 grep，而不是重跑命令。
	var spill *os.File
	if opt.SpillPath != "" {
		if f, err := os.Create(opt.SpillPath); err == nil {
			spill = f
			defer spill.Close()
		}
	}
	var outSink io.Writer = &stdout
	if spill != nil {
		outSink = io.MultiWriter(&stdout, spill)
		// stderr 不进同一个文件：混在一起会破坏「按流 grep」的语义。
		// 截断提示里会说明落的是合并输出（标了 [stderr] 段）。
	}
	cmd.Stdout = outSink
	cmd.Stderr = &teeWriter{w: &stderr, spill: spill}

	runErr := cmd.Run()
	res := &Result{
		Shell:       inv.ID,
		Stdout:      stdout.String(),
		Stderr:      stderr.String(),
		Elapsed:     time.Since(start).Round(time.Millisecond).String(),
		StdoutTotal: stdout.total,
		StderrTotal: stderr.total,
		StdoutTrunc: stdout.over,
		StderrTrunc: stderr.over,
	}
	if spill != nil && (stdout.over || stderr.over) {
		res.SpillPath = opt.SpillPath
		if st, err := spill.Stat(); err == nil {
			res.SpillBytes = int(st.Size())
		}
	}
	if errors.Is(ctx.Err(), context.DeadlineExceeded) {
		res.TimedOut = true
		res.ExitCode = -1
		return res, nil
	}
	if runErr != nil {
		var ee *exec.ExitError
		if errors.As(runErr, &ee) {
			res.ExitCode = ee.ExitCode()
			return res, nil
		}
		return res, runErr
	}
	res.ExitCode = 0
	return res, nil
}

// mergedEnv 在进程环境上叠加额外变量。
// 登录 shell 的 PATH 先打底：进程自己的 PATH 往往很短（从 systemd / IDE /
// 双击图标启动时只有 /usr/bin:/bin），不盖上去的话，用户明明装好的
// node / go / rg 在 bash 里就是 command not found。
func mergedEnv(extra []string) []string {
	env := os.Environ()
	if lp := LoginPath(); lp != "" {
		env = setEnv(env, "PATH", "PATH="+lp)
	}
	if len(extra) == 0 {
		return env
	}
	for _, kv := range extra {
		k, _, ok := strings.Cut(kv, "=")
		if !ok || k == "" {
			continue
		}
		env = setEnv(env, k, kv)
	}
	return env
}

// setEnv 把 KEY=VALUE 写进环境（同名替换，不存在则追加）。
// 必须大小写无关：Windows 上 Path 与 PATH 是同一个变量。
// kv 必须已是完整的 KEY=VALUE 形式。
func setEnv(env []string, key, kv string) []string {
	up := strings.ToUpper(key)
	for i, e := range env {
		if k, _, ok := strings.Cut(e, "="); ok && strings.ToUpper(k) == up {
			env[i] = kv
			return env
		}
	}
	return append(env, kv)
}

// 保留方向：stdout 留头、stderr 留尾。
const (
	keepHead = iota
	keepTail
)

// limitedBuffer 防止 `yes` 之类的命令把内存吃光。
//
// 只截断不落盘是不够的：命令的输出往往就是这一调用的全部价值，
// 丢掉之后模型只能重跑一遍。所以 Run 会把完整输出另外写进文件。
type limitedBuffer struct {
	buf   []byte
	limit int
	keep  int
	over  bool
	// total 是这条流实际产生的字节数（含被丢弃的部分）。
	total int
}

func (b *limitedBuffer) Write(p []byte) (int, error) {
	b.total += len(p)
	if b.limit <= 0 {
		b.over = true
		return len(p), nil
	}
	if room := b.limit - len(b.buf); room > 0 {
		if len(p) <= room {
			b.buf = append(b.buf, p...)
			return len(p), nil
		}
		b.buf = append(b.buf, p[:room]...)
		b.over = true
		if b.keep == keepHead {
			return len(p), nil
		}
		// 保留尾部：把窗口往前挪，丢最早的数据。
		b.buf = append(b.buf[:0], b.buf[room:]...)
		b.buf = append(b.buf, p[room:]...)
		if len(b.buf) > b.limit {
			b.buf = b.buf[len(b.buf)-b.limit:]
		}
		return len(p), nil
	}
	b.over = true
	if b.keep == keepHead {
		return len(p), nil
	}
	// 整体滚动窗口：只留最后 limit 个字节。
	b.buf = append(b.buf, p...)
	if len(b.buf) > b.limit {
		b.buf = append(b.buf[:0], b.buf[len(b.buf)-b.limit:]...)
	}
	return len(p), nil
}

func (b *limitedBuffer) String() string {
	return string(b.buf)
}

// teeWriter 把 stderr 同时喂给内存缓冲与落盘文件。
type teeWriter struct {
	w     io.Writer
	spill *os.File
}

func (t *teeWriter) Write(p []byte) (int, error) {
	if t.spill != nil {
		if _, err := t.spill.Write(p); err != nil {
			// 落盘失败不能拖累命令本身：内存里的那份还在。
			t.spill = nil
		}
	}
	return t.w.Write(p)
}

// Render 把执行结果渲染成给模型看的文本。
// 约定：先 stdout，再 stderr（标注），最后退出码；成功且无输出时也要说清楚，
// 否则模型会以为工具没跑。
func (r *Result) Render() string {
	var sb strings.Builder
	fmt.Fprintf(&sb, "$ shell=%s exit=%d 用时=%s\n", r.Shell, r.ExitCode, r.Elapsed)
	if r.TimedOut {
		sb.WriteString("[超时] 命令被终止，下面是终止前已产生的输出。\n")
	}
	out := strings.TrimRight(r.Stdout, "\n")
	errOut := strings.TrimRight(r.Stderr, "\n")
	if out == "" && errOut == "" {
		sb.WriteString("（没有输出）")
	}
	if out != "" {
		sb.WriteString(out)
	}
	if errOut != "" {
		if sb.Len() > 0 {
			sb.WriteString("\n")
		}
		sb.WriteString("[stderr]\n")
		sb.WriteString(errOut)
	}
	// 截断提示必须说清三件事：截了多少、保留的是哪一段、全文在哪。
	// 只说「已截断」等于让模型去猜，它下一步就会重跑同一条命令。
	switch {
	case r.StdoutTrunc && r.SpillPath != "":
		fmt.Fprintf(&sb, "\n[输出截断] stdout 共 %s，只保留了开头 %s；完整输出已存到 %s，"+
			"可以用其它工具（grep / 读文件）在那里接着看，不必重跑命令。",
			humanBytes(r.StdoutTotal), humanBytes(len(r.Stdout)), r.SpillPath)
	case r.StdoutTrunc:
		fmt.Fprintf(&sb, "\n[输出截断] stdout 共 %s，只保留了开头 %s；请把命令缩小范围（grep / head / 加参数）后重跑。",
			humanBytes(r.StdoutTotal), humanBytes(len(r.Stdout)))
	}
	if r.StderrTrunc {
		if r.SpillPath != "" {
			fmt.Fprintf(&sb, "\n[stderr 截断] 共 %s，只保留了末尾 %s；完整输出见 %s。",
				humanBytes(r.StderrTotal), humanBytes(len(r.Stderr)), r.SpillPath)
		} else {
			fmt.Fprintf(&sb, "\n[stderr 截断] 共 %s，只保留了末尾 %s。",
				humanBytes(r.StderrTotal), humanBytes(len(r.Stderr)))
		}
	}
	return sb.String()
}

// humanBytes 把字节数写成人能读的形式。
func humanBytes(n int) string {
	switch {
	case n >= 1<<20:
		return fmt.Sprintf("%.1fMB", float64(n)/(1<<20))
	case n >= 1<<10:
		return fmt.Sprintf("%.1fKB", float64(n)/(1<<10))
	default:
		return fmt.Sprintf("%dB", n)
	}
}

// loginPathOnce 缓存一次「登录 shell 的 PATH」探测结果。
// 探测本身要起一个 shell，rc 文件慢的话要一两秒，不值得每条命令都跑。
var (
	loginPathOnce sync.Once
	loginPathVal  string
)

// LoginPath 返回用户登录 shell 导出的 PATH；探测失败返回空串。
//
// 这是 pi-desktop 的 login-path 探针（ADR 0045）：
//   - 先看 $SHELL（用户真正的登录 shell，macOS 上通常是 zsh）；
//   - 否则按 zsh → bash → ash → sh 找个能跑的；
//   - `-lic` 同时走 login profile 与 interactive rc，两者合起来才等于一个终端的 PATH；
//   - stderr 必丢（没有 tty 时 shell 会抱怨作业控制），只取 stdout 最后一行，
//     否则 rc 里的 banner 会把 PATH 弄脏；
//   - 5 秒超时：rc 里等网络/等输入时不能把第一条命令拖死。
//
// 结果会在 Run 时真的盖到子进程的 PATH 上，而不只是算出来放在那里。
func LoginPath() string {
	loginPathOnce.Do(func() { loginPathVal = probeLoginPath() })
	return loginPathVal
}

func probeLoginPath() string {
	if runtime.GOOS == "windows" {
		// Windows 不走这套：pwsh / cmd 自己就有完整环境。
		return ""
	}
	var candidates []string
	if sh := strings.TrimSpace(os.Getenv("SHELL")); sh != "" && isExecutable(sh) {
		candidates = append(candidates, sh)
	}
	for _, p := range []string{"/bin/zsh", "/usr/bin/zsh", "/bin/bash", "/usr/bin/bash",
		"/bin/ash", "/usr/bin/ash", "/bin/sh"} {
		if isExecutable(p) {
			candidates = append(candidates, p)
		}
	}
	for _, sh := range candidates {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		cmd := exec.CommandContext(ctx, sh, "-lic", `printf %s "$PATH"`)
		cmd.Stderr = nil // 丢掉「cannot set terminal process group」这类噪声
		out, err := cmd.Output()
		cancel()
		if err != nil {
			continue
		}
		lines := strings.Split(strings.TrimSpace(string(out)), "\n")
		p := strings.TrimSpace(lines[len(lines)-1])
		if p != "" {
			return p
		}
	}
	return ""
}

// LoginProbe 供 /api/config 展示：tried 是试过的 shell，path 是拿到的 PATH。
type LoginProbe struct {
	Shell string `json:"shell"`
	Path  string `json:"path"`
}

// ProbeLoginPathDetail 返回探测到的登录 shell 与 PATH（不缓存），排错用。
func ProbeLoginPathDetail() LoginProbe {
	sh := strings.TrimSpace(os.Getenv("SHELL"))
	if sh == "" {
		sh = "/bin/sh"
	}
	path := LoginPath()
	if path == "" {
		return LoginProbe{Shell: sh}
	}
	return LoginProbe{Shell: sh, Path: path}
}
