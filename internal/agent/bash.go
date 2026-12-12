package agent

import (
	"context"
	"crypto/sha1"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/jarvis-agent/jarvis/internal/config"
	"github.com/jarvis-agent/jarvis/internal/llm"
	"github.com/jarvis-agent/jarvis/internal/shell"
)

// bashSpillDir 是完整输出的落盘目录（放在数据目录下，重启后仍可查）。
func bashSpillDir(dataDir string) string {
	if dataDir == "" {
		return filepath.Join(os.TempDir(), "jarvis-bash-out")
	}
	return filepath.Join(dataDir, "bash-out")
}

// newSpillPath 给一次调用分配一个落盘文件。
// 用时间戳 + 命令哈希而不是随机数：出问题时人能在目录里认出是哪条命令。
func newSpillPath(dir, command string) string {
	sum := sha1.Sum([]byte(command))
	return filepath.Join(dir, fmt.Sprintf("%s-%s.log",
		time.Now().Format("20060102-150405.000"), hex.EncodeToString(sum[:])[:6]))
}

// bashTool 让贾维斯在用户自己的命令行里真正执行一条命令。
//
// 为什么不是一个「沙箱」：贾维斯是本地单用户 Agent，它要能 cd 到项目里跑
// `go test`、`git status`、`npm run build`，这些都必须发生在用户的真实环境里
// （同一个 HOME、同一套 PATH、同一个工作目录），否则「能跑」这件事没有意义。
// 真正的边界不是沙箱，而是「谁能访问这个服务」——server 默认只监听 127.0.0.1。
//
// 跨平台差异交给 internal/shell 处理：
//   - Windows 优先 pwsh7，其次 Windows PowerShell 5.1，再退 cmd，最后 Git Bash；
//   - macOS / Linux 走 bash -lc（没有 bash 就 zsh / sh），登录 shell 保证
//     nvm / homebrew / conda 装的东西也在 PATH 上。
func bashTool(cfg config.ToolsConfig, dataDir string) ToolImpl {
	def := cfg.BashTimeoutSecs
	if def <= 0 {
		def = 120
	}
	return ToolImpl{
		Def: llm.Tool{
			Name: "bash",
			Description: "在用户自己的终端里执行一条命令并返回输出（stdout / stderr / 退出码）。" +
				"适合：跑测试、看 git 状态、列目录、查文件内容、执行构建脚本。" +
				"不适合：需要交互输入的命令（vim、ssh 登录、需要 Enter 确认的提示）、需要长时间驻留的进程（用 & 放后台或 setsid）。" +
				"命令在当前工作目录下非交互执行，超时会杀掉进程并返回已产生的输出。" +
				"不要用它做需要人工确认的破坏性操作。",
			Schema: schema(map[string]any{
				"type": "object",
				"properties": map[string]any{
					"command": map[string]any{
						"type":        "string",
						"description": "要执行的命令，可以包含管道、重定向、&& 等 shell 语法",
					},
					"timeout_secs": map[string]any{
						"type":        "integer",
						"description": fmt.Sprintf("超时秒数，默认 %d，最大 1800。编译 / 测试这类慢命令请显式调大", def),
						"minimum":     1,
						"maximum":     1800,
					},
					"cwd": map[string]any{
						"type":        "string",
						"description": "工作目录，留空则用默认目录",
					},
				},
				"required": []string{"command"},
			}),
		},
		Run: func(ctx context.Context, args json.RawMessage) (string, error) {
			var a struct {
				Command     string `json:"command"`
				TimeoutSecs int    `json:"timeout_secs"`
				Cwd         string `json:"cwd"`
			}
			if err := json.Unmarshal(args, &a); err != nil {
				return "", fmt.Errorf("参数解析失败: %w", err)
			}
			if strings.TrimSpace(a.Command) == "" {
				return "", fmt.Errorf("command 不能为空")
			}
			timeout := def
			if a.TimeoutSecs > 0 {
				timeout = a.TimeoutSecs
			}
			if timeout > 1800 {
				timeout = 1800
			}
			workDir := strings.TrimSpace(a.Cwd)
			if workDir == "" {
				workDir = cfg.WorkDir
			}
			// 输出被截断时把全文落盘，渲染里点名路径，让模型接着 grep
			// 而不是把同一条命令重跑一遍（pi-desktop 的 spill 语义）。
			spill := newSpillPath(bashSpillDir(dataDir), a.Command)
			if err := os.MkdirAll(filepath.Dir(spill), 0o755); err != nil {
				spill = ""
			}
			res, err := shell.Run(ctx, a.Command, shell.RunOptions{
				ShellID:   cfg.Shell,
				WorkDir:   workDir,
				Timeout:   time.Duration(timeout) * time.Second,
				SpillPath: spill,
			})
			// 没截断就不用留这个文件：空文件堆积只会让人误以为有内容。
			if err == nil && res.SpillPath == "" && spill != "" {
				_ = os.Remove(spill)
			}
			if err != nil {
				return "", err
			}
			return res.Render(), nil
		},
	}
}

// ShellsInfo 返回当前平台的 shell 目录，供设置界面下拉选择。
func ShellsInfo(configured string) shell.Catalog {
	return shell.Current(configured)
}
