# 贾维斯 · 架构文档

本文档描述系统的**实际技术选型与运行时结构**，所有内容均对照代码核对过（不是设想稿）。
设计动机与算法依据见 `docs/DESIGN.md`，踩坑记录见 `docs/DEVLOG.md`。

---

## 1. 总览

**一句话**：一个单二进制、零外部依赖的长期陪伴型 Agent。Go 写后端并把前端一起 `go:embed` 进二进制，数据落在本地一个 SQLite 文件里，模型通过 HTTP 接任意 OpenAI / Anthropic 兼容端点。

```
┌──────────────────────────────────────────────────────────┐
│  单个可执行文件 (CGO_ENABLED=0, 17 MB)                     │
│                                                          │
│  ┌────────────────────┐      ┌────────────────────────┐  │
│  │ 内嵌前端 (go:embed) │◄────►│ net/http + WebSocket   │  │
│  │ React 18 SPA        │      │ Go 1.22+ ServeMux 路由  │  │
│  └────────────────────┘      └───────────┬────────────┘  │
│                                          │               │
│                              ┌───────────▼────────────┐  │
│                              │  agent 认知循环         │  │
│                              │  mind  状态机           │  │
│                              │  memory 检索/遗忘/巩固   │  │
│                              └───────────┬────────────┘  │
│                                          │               │
│                              ┌───────────▼────────────┐  │
│                              │ store: SQLite (纯 Go)   │  │
│                              └────────────────────────┘  │
└──────────────────────────┬───────────────────────────────┘
                           │ HTTPS (SSE 流式)
                ┌──────────▼──────────┐
                │ 外部 LLM 端点        │
                │ OpenAI / Anthropic  │
                │ 协议兼容即可          │
                └─────────────────────┘
```

**关键取舍**：没有 Redis、没有消息队列、没有向量数据库、没有独立的 Web 服务器。
所有中间件角色都由**进程内组件 + 单个 SQLite 文件**承担。理由是单人长期陪伴场景下，
数据量级（记忆 10³~10⁵ 条、消息 10⁴ 条）远未到需要外部中间件的程度，
而零依赖换来的部署体验（拷一个二进制 + 一个 data 目录就走）是这个项目的核心优势。

---

## 2. 技术栈清单

### 2.1 后端

| 类别 | 选型 | 版本 | 用途与说明 |
|---|---|---|---|
| 语言 | Go | 1.23（go.mod）；实测 1.25.10 通过 | 无 CGO，可静态交叉编译 |
| HTTP | `net/http` 标准库 | — | Go 1.22+ 方法+路径模式路由（`GET /api/sessions/{id}`），未用第三方框架 |
| WebSocket | `github.com/gorilla/websocket` | v1.5.3 | 唯一的实时推送通道（`/ws`） |
| 数据库 | `modernc.org/sqlite` | v1.34.4 | **纯 Go 实现的 SQLite**，无 CGO，是能静态编译单二进制的关键 |
| 配置 | `gopkg.in/yaml.v3` | v3.0.1 | YAML + 环境变量双层覆盖 |
| ID | `github.com/google/uuid` | v1.6.0 | 消息 / 会话 / 记忆主键 |
| 前端内嵌 | `embed` 标准库 | — | `//go:embed all:webdist` |
| 流式解析 | `bufio.Scanner` 手写 SSE | — | 未用第三方 SSE 库；手工解析 `data:` 行，见 §4.2 |
| HTTP 客户端 | `net/http` + 自建 `Transport` | — | 连接池 64 / 单主机 16 / 空闲 90s |

直接依赖只有 4 个，其余 12 个都是它们带进来的 indirect。
数学（余弦相似度、BM25、指数衰减、递归下降求值器）、分词、HTML 转文本、
JSON 抽取全部手写，**没有引入任何 NLP / 向量 / 检索库**。

### 2.2 前端

| 类别 | 选型 | 版本 | 用途与说明 |
|---|---|---|---|
| 框架 | React | 18.3 | 函数组件 + Hooks，无 Redux/状态库 |
| 语言 | TypeScript | 5.6 | 严格模式 |
| 构建 | Vite | 5.4 | `outDir` 直接指向 `internal/web/webdist`，供 `go:embed` 消费 |
| 组件库 | antd (Ant Design) | 5.21 | 暗色主题（`theme.darkAlgorithm`）+ `zhCN` locale；只用在表单、分段控件、Tooltip 等 |
| 图标 | `@ant-design/icons` | 5.5 | — |
| Markdown | `react-markdown` + `remark-gfm` | 9.1 / 4.0 | 助手正文渲染，支持表格（横向滚动）、代码块（语言标签 + 复制） |
| 时间 | `dayjs` | 1.11 | 相对时间显示 |
| 样式 | 手写 CSS + CSS 变量 | — | `styles.css` 单文件 3286 行；**未用** Tailwind / CSS-in-JS |
| 图表 | 手写 SVG | — | 遗忘曲线（`MindPanel`）、记忆关系图（`MemoryPanel`，可缩放/平移，见 §4.9），配合 `ResizeObserver` 按 CSS 像素绘制 |

前端自研的两个关键点：

- **`useElementSize`（`useSize.ts`）**：用 `ResizeObserver` 观测容器尺寸。
  SVG 若沿用固定 `viewBox` 再缩放，窄屏上文字会一起缩小到看不清，
  所以按实际像素画网格和文字。
- **`ErrorBoundary`**：包住三个面板，单个面板渲染异常时不会卸载整棵 React 树变成黑屏
  （起因是一次 `points: null` 导致的白屏事故，见 §7.3）。

### 2.3 构建与交付

| 类别 | 选型 | 说明 |
|---|---|---|
| 构建编排 | `Makefile` | `make build` = 前端 `vite build` → Go `build`；`build-go` 只编后端 |
| 容器 | 多阶段 `Dockerfile` | `node:20-alpine`（构建前端）→ `golang:1.23-alpine`（编二进制）→ `alpine:3.20`（运行，~20 MB） |
| 交叉编译 | `make build-all` | linux/darwin/windows × amd64/arm64，全部 `CGO_ENABLED=0` |
| 版本控制 | 已 `git init`（MIT） | 提交需用户提供凭证（环境内无 SSH key / gh / PAT） |

产物尺寸：二进制 **13.3 MB**（`make build`，`-s -w` 剥离符号；未剥离约 18.6 MB），
其中内嵌前端 2.0 MB（首屏 JS 1.21 MB / gzip 387 KB + 按需 chunk 308 KB / gzip 96 KB +
xlsx 500 KB / gzip 162 KB + CSS 47 KB / gzip 11 KB）。

---

## 3. 代码结构与职责边界

```
cmd/jarvis/main.go        进程入口：配置加载 → 依赖装配 → 优雅关闭
internal/config           默认值 / YAML / 环境变量三层合并，配置归一化
internal/llm              模型访问层：统一消息模型 + OpenAI/Anthropic 双协议 + 向量
  ├ types.go              Block/Message 统一表示（可无损映射两种协议）
  ├ openai.go             /chat/completions SSE 解析、工具调用增量拼装、3 次重试
  ├ anthropic.go          /v1/messages 协议适配（含 thinking 分支）
  ├ complete.go           一次性 JSON 抽取（CompleteJSON）+ JSON 容错剥离
  ├ embed.go              向量端点（批量 + 分批）
  └ factory.go            按协议构造客户端；embedding 未配置时返回 nil
internal/store            SQLite：schema、迁移、消息、历史修复
internal/memory           记忆系统：编码 / 混合检索 / 图扩散 / 遗忘 / 巩固 / 统计
  ├ engine.go             门面 + 内存索引（vec/ent）+ Retrieve 六阶段流水线
  ├ bm25.go               BM25 与分数融合（scoreFusion / RRF）
  ├ tokenize.go           中英混排分词、实体抽取、内容词与自信息加权
  ├ prior.go              汉字频率先验（背景 IDF 平滑）
  ├ hashembed.go          零依赖哈希向量（Hashing Trick）
  └ coding.go             记忆抽取提示词、Retention 遗忘曲线、巩固、图数据、导入导出
internal/mind             内在状态：大五人格 / PAD 情绪 / 关系向量 + OCC 认知评价
internal/agent            认知循环：Turn / 工具 / 提示词 / 反思 / 主动调度
internal/server           HTTP API + WS Hub + 中间件 + 内嵌静态资源
internal/web              go:embed 前端产物
internal/e2e              端到端测试：假 LLM 打真全链路
web/                      Vite + React + antd 前端源码
```

依赖方向严格单向，无循环：

```
cmd → server → agent → {mind, memory, llm, store}
                mind  → {llm, store}
                memory→ {llm, store}
```

`store` 是最底层，不 import 任何业务包；`llm` 只依赖 `config` 的类型。

---

## 4. 关键实现机制

### 4.1 一轮对话的完整时序

`POST /api/chat` 只做**受理**（校验 + 立即返回 200），真正执行在 goroutine 里，
结果全部通过 WebSocket 推送。这样长推理不会卡住 HTTP 连接，也不会因浏览器超时而中断。

```
浏览器                    Go 服务                          外部
  │                         │                               │
  ├── POST /api/chat ──────►│ 校验会话/Key → 200 {ok,session_id}
  │                         ├─ go Turn(ctx, 6min timeout)
  │◄─── WS: user ───────────┤ 落库用户消息
  │◄─── WS: think ──────────┤ ① 认知评估（小模型 appraise）
  │◄─── WS: appraisal ──────┤    → 情绪增量/关系调整/人格漂移
  │◄─── WS: state ──────────┤
  │◄─── WS: think ──────────┤ ② 记忆检索（混合检索 + 图扩散）
  │◄─── WS: recall ─────────┤    → 命中则逐条推送
  │◄─── WS: reasoning ──────┤ ③ 主推理 generate()（流式，最多 6 轮工具循环）
  │◄─── WS: token ──────────┤       ├─ 推理增量（reasoning_content）
  │◄─── WS: tool ───────────┤       ├─ 正文增量
  │                         │       └─ 工具调用 → 执行 → 结果回灌
  │◄─── WS: done ───────────┤ ④ 落库助手消息 → 推送完整 thought/tools/usage
  │                         ├─ ⑤ state 保存 + go postTurn (后台)
  │                         │     ├─ 记忆编码（小模型抽取 → 去重 → 入图）
  │                         │     └─ 每 N 轮：巩固 + 遗忘
```

`Turn` 用 `atomic.Bool` 做互斥：上一轮未结束就返回「上一轮还在进行中」，
避免同一会话并发写入导致时序错乱。

### 4.2 双协议模型层

内部用一套**统一消息模型**（`Message`/`Block`，块类型 `text` / `tool_use` /
`tool_result` / `thinking` / `image`），再分别映射：

- **OpenAI 兼容**（OpenAI / DeepSeek / Moonshot / 通义 / vLLM / Ollama / OneAPI）：
  扁平 `messages` + `tools`，工具调用是并行数组；
- **Anthropic**：`content` blocks，工具调用与结果都是块，含 `thinking` 分支。

流式处理要点：
- 手工解析 SSE `data:` 行，跳过注释行与空行；4 MB 行缓冲上限；
- 兼容两种推理字段 `reasoning_content` 与 `reasoning`（不同厂商命名不一）；
- **兼容忽略 `stream=true`、直接返回整包 JSON 的端点**——按 `Content-Type` 判断后走非流式分支；
- 工具调用参数是跨 chunk 的增量字符串，按 `index` 归并到同一个块再拼接；
- 重试：`1 + max_retries` 次、固定间隔（0 就不睡）、4xx 不重试；
  **ctx 是硬边界**（`http.NewRequestWithContext` + 每次尝试前查 `ctx.Err()`），
  用户点停止或超时立刻收手，而不是把 200 次重试跑完；
- 失败时保留已经流出的正文并追加中断说明，落库用 `context.WithoutCancel`，
  避免「跑很久之后回复消失」。下文 §7.4–§7.6 有这个缺陷的完整拆解。

### 4.3 记忆检索流水线（`memory.Retrieve`）

六阶段，任一阶段为空都降级到「最近记忆」而不是返回错误：

```
1. 词法召回   BM25（内存索引）+ 汉字频率先验平滑
2. 向量召回   余弦相似度；弱向量有置信度闸门（哈希模式 0.22 / 真实模型 0.30）低于门槛整条通道丢弃
3. 实体召回   查询词 → 实体表 → 关联记忆
4. 分数融合   通道内 max 归一化后加权求和（BM25 取 sqrt 压长尾）
5. 图扩散     查询→实体→记忆→共现实体→邻居记忆（两跳，一跳衰减）
6. 多信号排序 0.36·相关性 + 0.24·重要度 + 0.20·新近性 + 0.16·强度 + 0.04·情绪 + kind 加成
```

两个刻意的设计：

- **不用纯 RRF**。RRF 只看名次、丢弃绝对分差，而本项目语料小（几百条），
  BM25 的 `3.25 vs 2.60` 恰恰是判断相关性的唯一可靠证据。改用「通道内归一化 + 保留分差」。
- **中文无词典分词**。CJK 按「单字 + 二元组」切，再用**汉字频率先验**做 IDF 平滑
  （`df_eff = n·w + df_obs·(1-w)`，`w = 1/(1+n/40)`）：语料越小越信先验，越大越信观测。
  这等价于自动生成的语料无关停用词表，比手写列表稳。
- **内容词自信息加权**（`ContentOverlap`）：命中「猫」（罕见，~3.0 bit）远比命中「叫」
  （高频功能字，~1.4 bit）更有说服力。权重用 `-log P(token)` 而非常数，自动规避了
  「不知道它是名词、但知道它罕见」的问题。

### 4.3.1 记忆之间的链（`memory_links`）

检索之外，记忆之间还有一张**共现图**：写入时找最近的 3~4 个邻居建链
（Zettelkasten 式），图扩散阶段沿它走两跳。它和 `edges`（实体三元组）是两张不同的图：

| 表 | 连的是 | 用途 |
|---|---|---|
| `memory_links` | 记忆 ↔ 记忆（按向量相似度） | 图扩散：「想起这件事，连带想起那件事」 |
| `edges` | 实体 → 关系 → 实体 | 关系图上的三元组展示 |

**阈值必须与「用哪种向量」绑定**。哈希退化模式下相似度整体低一个量级
（实测 79 条记忆的 3081 个两两相似度，中位数只有 0.069），
所以哈希模式用 `0.35`、真实 embedding 用 `0.55`——都不是"召回闸门"那个数，
建链是永久写入，比召回更严格。历史记忆靠 `Engine.RebuildLinks` 一次性补建
（kv 标记幂等，只补不删）。详见 DEVLOG「知识实体 75 / 记忆链接 3」。

### 4.4 遗忘曲线

```
retention(t) = exp(-Δt_days / S)
S = 2.3·e^{3.6·importance} + 2.5·access_count + 6·emotional   （pinned 加 1e5）
```

`importance` 取**指数**而非线性：人类对重要事件的衰减不是缓慢变好而是近乎不衰减
（闪光灯记忆）。线性模型会让日常偏好和人生大事以同一速率遗忘。
`retention < archive_threshold`（默认 0.12）即归档（软删除，可恢复）。

### 4.5 内在状态机

三层结构，全部落在 `mind_state` 单行表：

- **人格**：大五（OCEAN）向量，`Drift` 每轮只推动 ±0.003·salience，长期才可见；
- **情绪**：PAD 三维，`DecayMood` 按 `e^{-0.006·minutes}` 回归人格基线（约 2 小时半衰），
  `ApplyDelta` 带情绪惯性饱和（已强则同向更难推动）；
- **关系**：信任/亲密/尊重/熟悉四维，依据社会渗透理论——熟悉度只随互动次数边际递减增长，
  亲密来自自我披露与情绪深度，信任来自被认可、被冲突削减但不清零。

`TrustTier()` 把连续量离散成「初识 → 熟悉 → 信任 → 亲近 → 知己」，
`Tone()` 再把情绪+关系翻译成**具体表达约束**（例如亲密 < 0.25 时注入
「保持礼貌的距离感，不要假装熟络，不要主动调侃或使用爱称」），直接拼进系统提示。

### 4.6 主动开口调度

`Scheduler` 每 5 分钟 tick 一次，五道闸门全过才开口：
空闲时长 ≥ `min_idle_minutes`（默认 180）→ 距上次主动 ≥ `cooldown_minutes`（240）→
今日配额 < 3 → 关系够近（熟悉 ≥ 0.15 或亲密 ≥ 0.2）→ 非凌晨 1–8 点。

「由头」必须具体：未完成的 goal、高重要度近期记忆、久未联系的时长、关系阶段，
四类候选中随机取一条。没有由头就不发——泛泛的「在吗」没有价值。
每日配额用**本地时区零点**统计（不能用 `Truncate(24h)`，那是 UTC 截断，东八区会错 8 小时）。

### 4.7 上下文压缩与巩固分离

两个常被混淆的机制，本项目严格分开：

| | `compactSession` | `Consolidate` |
|---|---|---|
| 对象 | 会话消息 | 长期记忆 |
| 产出 | 滚动摘要（存 `sessions.summary`） | 洞察型记忆（存 memories，kind=reflection） |
| 用途 | 喂给主模型的对话上下文 | 通过检索自然回到上下文 |
| 触发 | 消息数超阈值 | 每 N 轮用户消息 |

**关键**：巩固产出的洞察**不写** `session.summary`。把「关于这个人的规律」
当成「刚才说过的话」喂给主模型，会让它误以为那是对话内容。

### 4.8 bash 工具与平台 shell 目录（`internal/shell`）

模型要能真干活，就得能真跑命令；而「在用户自己的命令行里跑一条命令」这件事
在不同系统上差别很大（参考 pi-desktop 的 `host-core/src/tools/shell.rs`）：

| 平台 | 降级链 | 调用形式 |
|---|---|---|
| Windows | `pwsh7` → `powershell 5.1` → `cmd` → `Git Bash` | PowerShell 走固定非交互脚本；cmd 走 `/D /Q /S /C` + `chcp 65001` |
| macOS / Linux | `ash` → `bash` → `zsh` → `sh` | `-lc`（登录 shell，带上用户的 rc 与 PATH） |

四条硬约束：

1. **只接受稳定 id，不接受任意可执行文件路径**——否则等于把「跑我指定的程序」
   变成「跑任意程序」，绕过所有权限假设；
2. **每次执行前重探**：用户可能刚装完 pwsh，而进程已经跑了一小时，
   缓存路径必然过期；
3. **Unix 要注入用户登录 shell 的 PATH**：进程自己的 PATH 常常是 systemd / IDE
   给的短版本，nvm / homebrew / conda 装的命令全都找不到（`mergedEnv` 必须真的写
   `PATH=<login PATH>`，只探测不注入等于没做）；
4. **超时杀整棵进程树**：独立进程组 + 自定义 `cmd.Cancel` + `killTree`。
   只杀直接子进程会让 `Wait` 一直卡住（孙子进程还握着管道）。

长输出超限时，完整内容落盘到 `<data_dir>/bash-out/`，返回里给出路径与全量字节数，
模型可以再用 bash 去 grep 那个文件——比截断后自己也看不见中间那段好得多。

结果落库位置：工具调用与结果进 `messages.tools_json`（前端读 `tools[]`），
和正文 `content` / 附件 `attachments_json` 是三个不同的槽；`blocks` 是喂模型时的视图，
不是存储格式。断言写错槽位会一直表现为「工具跑了但结果看不到」。

### 4.9 记忆关系图：缩放与自适应

48 个实体、64 条关系的图塞进 1066×608 的视口，必然显得挤。要同时解决两件事：
**能缩放**（看全局 ↔ 看某一项），以及 **fit 的测量口径要正确**。

fit 原来只按节点圆点的 bbox 算可用空间。可名字画在圆点下方、明显比圆点宽，
于是「圆点刚好填满」而左右两侧的名字被视口边缘切掉；缩到 60% 时底部一排名字
也一起被裁。现在的 `measure(k)` 把**标签的屏幕宽度**算进 bbox（CJK ≈ 1em、
西文 ≈ 0.55em），并且因为字号是 `10/k`（屏幕尺寸恒定），留白按屏幕像素给
（`padTop 46 / padBottom 34 / padX 26`），迭代两次收敛 k。

交互：滚轮/捏合以鼠标为锚点缩放（锚点世界坐标必须不动）、工具条
「缩小/放大/适配/1:1/对数滑杆/百分比/展开」、键盘 `+ - 0 1` 与方向键平移、
双击空白适配、双击节点放大到中心。拉远只画骨架标签（mentions 门槛 + 屏幕空间
碰撞剔除），放大后名字与关系标签自然浮出来。

CDP 实测（1500×980，视口 1066×608）：自适应 k=0.57~0.61、fillH 91~98%、
越界 0；滑杆拖到 2× → k=1.973（目标 2.01），拖到 0% → 0.12、100% → 6.00；
滚轮放大到 2.5× 后锚点漂移 0.36px / 1.39px。

**绘制必须分三层**：全部线 → 节点圆点 → 全部文字。早期版本每条边把自己的
`<line>` 和 `<text>` 画在同一个 `<g>` 里，SVG 按 DOM 顺序绘制，于是后面的线
直接划在已画好的文字上——实测单个标签最多被 26 条线横穿，字被切成碎片。
文字层用 `stroke` + `paint-order="stroke"` 做底色描边（跟着字形轮廓，
不挡邻居），并且同一对节点之间的多条关系（`用户→贾维斯` 有 9 条）沿边分散
+ 法向错开 + 放置时碰撞消解，把标签位置算好后交给渲染层直接用。
18 个「视口 × 缩放」组合实测文字重叠从 1~15 处降到 **0**（详见 DEVLOG）。

### 4.10 两个模型端点：Chat 与 Fast

| 端点 | 职责 | 配置段 |
|---|---|---|
| `chat` | 跟用户说话、工具循环 | `chat:` |
| `fast` | 内心评估、记忆编码、会话摘要 | `fast:` |

两者是**可以完全独立的端点**：各自的协议、地址、API Key、模型、推理级别、
思考三旋钮、最大输出、模态。最常见的配法是「贵的大模型对话 + 便宜的小模型做后台」，
两家的 Key 往往还不是同一个。

`fast.follow_chat: true`（默认，也是老配置的兼容行为）时严格跟随：
`syncFast` 里整体 `c.Fast = c.Chat`，**只**把温度 / 最大输出 / 超时三个
「辅助请求该有多轻」的值保留回 Fast。早期版本还保留了 Fast 上残留的推理旋钮，
于是界面写着「使用主模型」、实际发出去的却是上一次独立配置留下的 `low`，
用户在界面上根本看不到（详见 DEVLOG「跟随就是严格跟随」）。

设置页是两列：左 chat、右 fast，右上角一个「使用主模型 / 独立配置」开关。
跟随开关**必须和两列所有字段在同一个 `Form` 里**，否则点了不提交（§7.6）。
推理控件的形状由**该列自己的协议**决定：OpenAI 只有「推理级别」，
Anthropic 有三个旋钮（思考模式 / 思考深度 / 思考预算）。

### 4.11 主动分享与文档预览

`share` 工具让贾维斯把资源**交给**用户（与用户给它的 `Attach` 正好反向）：
成功后产出一份卡片数据随消息落库，前端渲染成图片/音频/视频/网页/文件卡片。

预览分三条路径，全部在浏览器里完成，文件不出本机：

| 类型 | 解析 | 渲染 |
|---|---|---|
| PDF / 图片 / 音视频 | 浏览器原生 | `<iframe>` / `<img>` / `<audio>` / `<video>` |
| xlsx / xls / ods | SheetJS（动态 import） | 表格（行号 + 粘性表头） |
| csv / tsv / 分隔文本 | 自写 RFC4180 解析 | 表格（自动识别 `,` `\t` `;` `\|`） |
| docx | mammoth（动态 import） | sandbox iframe |
| json / 代码 / markdown / 文本 | 各自渲染器 | 格式化 / 行号 / GFM |
| html | — | sandbox iframe（见下） |

### 4.11.1 网页预览的沙箱策略

网页预览必须**能交互**——分享一个笑话机、一个小游戏、一个带筛选的报表，
按钮点不动就等于没预览。但也不能给完整权限：那是一段陌生人写的代码，
跑在本站源下。

| sandbox 取值 | 脚本 | 读到本站 cookie/DOM | 结论 |
|---|---|---|---|
| `""` | 禁 | 禁 | 太严，交互页全废（曾用这个） |
| `allow-scripts allow-same-origin` | 开 | **能** | **等于没沙箱**：同源文档可 `frameElement` 摘掉自己的 sandbox |
| `allow-scripts`（现行） | 开 | 禁（不透明源） | 正确 |

**`allow-scripts` 与 `allow-same-origin` 同时给会互相抵消**。只给前者时文档处于
不透明源（`location.origin === 'null'`），脚本能跑但拿不到主站任何东西。
另加 `allow-forms`（表单）/ `allow-popups`（`target=_blank`）/ `allow-modals`
（`alert`）/ `allow-downloads`，但**不给** `allow-top-navigation`（那能把主站导航走）。

**存储垫片是必需的，不是可选项**。不透明源里 `localStorage` 一碰就抛
`SecurityError`，而大量正常页面第一行就是 `localStorage.getItem('theme')`——
整段脚本崩在那一行，**表现与被禁脚本完全一样**（按钮不动、计数全 0），
很容易误判成「沙箱没放开」。`injectStorageShim` 注入内存版 Storage
（API 形状一致、不落盘），拼在 `<head>` 开头以保证先于页面脚本执行。

用户可在工具栏关掉「允许脚本」回到纯静态渲染（`sandbox=""`）。
A/B 对照与实测数据见 DEVLOG「HTML 预览点不动」。

**窄屏（H5）要按宽度收起控件**。工具栏在 320px 宽的设备上需要 369px：
类型标签 44 + 允许脚本 80 + 缩放 192 + 重载 22 + 间距。硬塞的后果是
「网页」标签被压成竖排两行、缩放档位被裁到只剩半个数字。分三级：

| 宽度 | 处理 |
|---|---|
| > 520px | 完整：4 档缩放 + 「允许脚本」文字 |
| ≤ 520px | 脚本开关只留图标（tooltip 说明）、缩放只留 3 档 |
| ≤ 380px | 隐藏缩放控件（用双指缩放代替） |

另外 `.doc-preview-bar > *` 一律 `flex:0 0 auto`，从根上禁止子元素被压扁。实测
320/360/390 三个宽度溢出均为 0。分享卡片的 MIME 也同理：折叠成
`Excel / Word / PDF` 短标签（完整值放 `title`），并且它是 `.share-meta` 里
**唯一可压缩项**，否则会把「下载」挤到第二行。

**缩放只作用于内容层**：容器固定 100% 宽，用 CSS `zoom`（参与布局，
放大后由外层 `overflow:auto` 出滚动条）。早期给 iframe 设 `width:150%`，
内容比弹窗宽 565px 被直接裁掉——这是用户报的「预览右边没了」的根因。

**预览格式可以由模型指定**：`share.preview`（`table/csv/tsv/json/text/code/
markdown/html/pdf/docx/image/audio/video`）。扩展名与 MIME 经常骗人
（.xls 其实是 HTML 表、.txt 是分号 CSV、.log 是 JSON），读过内容的一方更清楚。
前端优先用它，其次扩展名/MIME，最后加载后嗅探；不认识的取值直接丢弃。
前后端清单一致性由 `TestSharePreviewFormatListMatchesFrontend` 交叉校验。

mammoth / xlsx / react-markdown 都是动态 `import()`：首屏 1.21MB（gzip 387KB），
xlsx 拆成独立 chunk（500KB / gzip 162KB），只在真预览表格时下载。

---

## 5. 数据层

### 5.1 存储选型

SQLite（`modernc.org/sqlite`，纯 Go 转译版，无 CGO）单文件：
`{data_dir}/jarvis.db`，WAL 模式。

DSN 参数：`busy_timeout=10000` / `journal_mode=WAL` / `synchronous=NORMAL` / `foreign_keys=ON`，
并且 `SetMaxOpenConns(1)` —— SQLite 写入串行化，连接池开大会直接撞 `database is locked`。

向量以 `BLOB` 存储（float32 小端序），同时在内存里维护 `map[id][]float32` 索引，启动时全量载入。

### 5.2 表结构

| 表 | 作用 | 关键字段 |
|---|---|---|
| `sessions` | 会话 | `summary` 滚动摘要、`message_count` |
| `messages` | 消息 | `thought`（内心独白）、`tools_json`、`attachments_json`、`shares_json`（含模型指定的 `preview`）、`mood_json`、`seq`、`tokens_in/out`、`proactive` |
| `memories` | 长期记忆 | `kind`、`importance`、`emotional`、`access_count`、`pinned`、`archived`、`embedding` |
| `memory_links` | 记忆间共现链接 | `(a,b)` 主键 + `weight` |
| `entities` | 实体表 | `name` 主键、`kind`、`mentions` |
| `edges` | 关系三元组 | `(src, rel, dst)` 唯一 + `weight` |
| `mind_state` | 内在状态（单行） | 大五 + PAD + 关系四维 + `turns` |
| `mind_snapshots` | 每日状态快照 | `day` 唯一，用于历史曲线 |
| `proactive_log` | 主动开口记录 | `content`、`reason` |
| `kv` | 杂项/迁移标记 | `repair_thought_fragments_v*` 等幂等标记 |

迁移策略：`CREATE TABLE IF NOT EXISTS` + `ensureColumn`（查 `PRAGMA table_info` 后
`ALTER TABLE ADD COLUMN`），因为 SQLite 不支持 `ADD COLUMN IF NOT EXISTS`。
历史数据修复用 kv 标记做幂等，失败只 log 不阻止启动。

---

## 6. 接口层

### 6.1 HTTP API

31 个端点，全部在 `internal/server/routes.go` 注册（Go 1.22+ 方法+路径模式）：

```
GET    /api/health
GET/PUT /api/config              POST /api/config/test
GET/POST /api/models             远端模型列表（target=chat|fast，支持临时覆盖地址/Key）
GET/POST /api/sessions           GET/PATCH/DELETE /api/sessions/{id}
POST   /api/chat                 字段名是 message（不是 content）
GET    /api/live                 进行中一轮的快照（刷新/切会话时恢复流式界面）
POST   /api/uploads              GET /api/uploads/{name}   附件落盘与回源
GET/PUT /api/mind                GET /api/mind/history
GET/POST /api/memories           PATCH/DELETE /api/memories/{id}
GET    /api/memories/{search,stats,decay,graph,export}
POST   /api/memories/{import,consolidate}
POST   /api/proactive/trigger
GET    /ws                       WebSocket
```

### 6.2 WebSocket 事件

服务端 → 客户端的单向广播，`{type, data, at}` 信封：

| type | 载荷 | 前端用法 |
|---|---|---|
| `user` | 用户消息 id/content/seq | 提交后立刻回显（不等 HTTP 响应） |
| `think` | stage + text | 「体会 / 回想 / 计划」等内心独白 |
| `reasoning` | 推理增量 | 逐字追加到推理块 |
| `token` | 正文增量 | 逐字追加到正文 |
| `appraisal` | 认知评价对象 | 内在状态面板 |
| `recall` | 单条记忆（或 null） | 展示「想起了什么」，null 表示「没想起」 |
| `tool` | 工具 id/name/args/result | 工具调用卡片 |
| `state` | 完整内在状态 | 情绪/关系仪表 |
| `done` | message_id/content/usage/**thought**/tools | 收尾；带 thought 是为了刚生成就能看到推理 |
| `proactive_start` | hint / manual | 主动开口开始 |
| `error` | error | 顶部报错 |

设计要点：
- **`done` 携带完整 `thought`**。否则刚生成的消息要等刷新才看得到思考过程。
- **推理与内心独白进同一条按时间排序的缓冲**（`recordInner` 只记录不广播，
  `think` = `recordInner` + `send`）。早期版本推理单独存数组、落库时拼在最前，
  导致时间线倒置（详见 §7.2）。
- **慢客户端跳过而非阻塞**：`send chan` 满 512 时直接丢弃该条事件（`default` 分支），
  宁可丢思考过程也不拖慢 broadcast。
- 心跳：服务端 30s ping，读超时 120s。

### 6.3 中间件与路由隔离

三层洋葱：`recoverMW(logging(mux))`。

- `logging`：记录方法/路径/状态/耗时（跳过 `/api/health`）；
- `recoverMW`：单请求 panic 不打死进程。

`statusWriter` 包装 `http.ResponseWriter` 时必须实现三个接口，否则会出隐蔽 bug：

- `Hijack()` —— **不透传的话 WebSocket 升级永远 500**（回 101 时被中间件吃掉）；
- `Flush()` —— SSE / 流式响应会被缓冲住；
- `Unwrap()` —— 让 `http.ResponseController` 能拿到原始 writer（Go 1.20+ 约定）。

`spaGuard` 保护 `/api/` 与 `/ws` 前缀：Go 1.22+ 的 ServeMux 在没有精确匹配时会落到 `/`，
若直接把 SPA 挂在 `/`，一个写错方法或写错路径的 API 调用会返回 **200 + HTML**，
客户端 JSON 解析失败却不报错，极难排查。现在这类请求一律 404 + 提示。

静态资源优先级：`--static` 磁盘目录（开发）→ 内嵌 `webdist` → 占位 HTML。

---

## 7. 三个已修复的关键缺陷（架构级）

### 7.1 WebSocket 恒 500

中间件包装 `ResponseWriter` 后丢掉了 `Hijacker` 接口，`websocket.Upgrade` 必然失败。
修法：`statusWriter` 显式实现 `Hijack` / `Flush` / `Unwrap`。

### 7.2 推理刷新后变竖排

`generate()` 把流式 `reasoning_content` 的**每个字符增量**当独立记录 append，
落库 `strings.Join(thoughts, "\n")`。实时看的是拼接后的字符串所以正常，
只有重读库才暴露（真实库：46 行 / 平均每行 8.0 字）。

修法：一轮推理整段累积后一次性入账，并按「这句话讲完了吗」粘合 token 边界断行
（而不是按行长猜）；粘合英文时只认原始行有无前导空格（`from`+` context` 补空格，
`need`+`led` → `needled` 不补）。历史数据用 kv 标记做幂等迁移。

### 7.3 空列表导致整页黑屏

Go 的 nil slice 序列化成 JSON `null`，前端对 `null` 做 `.length`/`.map` 直接抛错，
React 卸载整棵树 → 黑屏。修法：API 层所有列表强制返回 `[]`，前端一律 `?? []`，
并加 `ErrorBoundary` 兜底。

### 7.4 一轮跑到很久之后「回复整体消失」

三个 bug 叠加，任何一个都能单独造成这个现象：

1. **落库用了已取消的 ctx**：超时/点停止后 `AppendMessage(ctx, …)` 必然返回
   `context canceled`，整轮白跑。改用 `context.WithoutCancel(ctx)`——
   超时恰是最需要把「跑到哪了」写下来的时刻；
2. **失败分支丢掉已流出的正文**：原代码用错误话术整条替换 `content`，
   模型已经说出的那半句当场蒸发。改为保留已产出部分 + 追加中断说明；
3. **重试不以 ctx 为边界**：`1+max_retries`（用户配了 200）乘以长超时，
   看起来就是「永远在跑」。每次尝试前查 `ctx.Err()`，退避等待也 select 到
   `ctx.Done()`，并保留 4xx 不重试。

### 7.5 `panic: close of closed channel`

保存设置 `Stop()` 一次、进程退出 `main` 又 `Stop()` 一次，同一个 `stop` channel
被 close 两遍 → panic 直接打死进程。修法：`stopOnce sync.Once` +
`started atomic.Bool`（后者防重复 `Start` 泄漏永不退出的 goroutine）。

### 7.6 设置页两列布局：跟随开关没进 Form

开关被放在 `<Form>` 外（只是视觉上在列头），点击后 `aria-checked` 与文案都变，
但提交的 patch 里没有 `fast_follow_chat`——`Form.Item` 不在 `Form` 上下文里，
值从没进 form store。修法：两列 + 列头开关共用一个 `Form` 实例，
`Form.Item name="fast_follow_chat" valuePropName="checked" noStyle` 嵌进列头。

---

## 8. 测试

150 个测试函数（agent 46 / llm 23 / shell 19 / memory 17 / e2e 12 / mind 11 /
config 10 / store 9 / server 3），分层：

| 层 | 位置 | 说明 |
|---|---|---|
| 单元 | `internal/{memory,mind,llm,config}` | 分词、BM25、融合、遗忘曲线、状态机、协议适配 |
| 集成 | `internal/agent` | 用 `httptest` 起假 LLM（SSE 假流），跑真 `Turn` |
| 端到端 | `internal/e2e` | 假 LLM + 真 HTTP + 真 WebSocket + 真 SQLite |
| 数据修复 | `internal/store/repair_test.go` | 碎片粘合、时间线重排、幂等性 |

端到端覆盖了 12 个场景，包括：完整对话+记忆写入、错误处理、持久化、内嵌前端可服务、
API 路由存在性、**空切片必须序列化成 `[]`**、SPA 回退、请求体上限、状态补丁、
主动开口、**WebSocket 穿过中间件升级**、**bash 工具真跑并回填到 `tools[]`**。

```bash
go test ./...              # 全量
go test ./internal/e2e/ -v # 端到端
make test                  # 两者都跑
```

---

## 9. 未做与已知限制

| 项 | 现状 | 原因 / 后续 |
|---|---|---|
| 鉴权 | **无**，`CheckOrigin` 放行所有来源 | 定位是本地单人工具；暴露公网前必须加反代 + 鉴权 |
| 多用户 | 不支持，`mind_state` 是单行表 | 数据模型按单用户设计 |
| 前端分包 | 首屏 1.21 MB（gzip 387 KB），xlsx/mammoth/markdown 已按需拆出 | 主要体积来自 antd；需要时再拆 |
| 向量索引 | 暴力遍历 `map` 逐个算余弦 | 语料 < 10⁵ 时可接受；再大需 HNSW/IVF |
| Anthropic thinking | 三旋钮（模式 / 深度 / 预算）+ 总档位均已接通，已在真实端点验证 | 预算须 ≥1024 且 < max_tokens，越界会被静默归一化 |
| Windows shell | pwsh7 → 5.1 → cmd → Git Bash 全链有单测，但未在真 Windows 上跑过 | 本机是 Alpine；`TestWindowsDegradeChain` 用注入的探测环境覆盖逻辑 |
| git | 已初始化（MIT），提交与推送需用户提供凭证 | 环境内无 SSH key / gh / PAT，不代为推送 |
| `internal/agent/tools.go` 的 `fetch` | 有 SSRF 防护（拒私网/回环/链路本地） | 但无出站限速 |

---

## 10. 部署与运行

```bash
# 构建（前后端一体）
make build                    # → bin/jarvis（13.3 MB，单文件）

# 运行
./bin/jarvis -addr 0.0.0.0:8080
# 开发：Vite 5173 + Go 8080，已配 /api 与 /ws 代理
# 容器：docker build -t jarvis . && docker run -p 8080:8080 -v $PWD/data:/data jarvis
```

配置优先级：`-config` 显式路径 → `config.yaml` → `config.local.yaml` → 默认值，
环境变量（`JARVIS_*`，兼容 `OPENAI_*` / `ANTHROPIC_*`）叠加在最上层。
界面里改的配置写入 `config.local.yaml`（`JARVIS_CONFIG` 可改），与启动配置分离，
保证环境变量仍是最高优先级。

数据目录：`jarvis.db` + WAL/SHM（拷文件即备份）、`uploads/`（附件与分享的资源，
`sanitizeAttachments` 只认这里面的真实文件）、`bash-out/`（bash 长输出落盘，
供模型再 grep）。
