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
| 样式 | 手写 CSS + CSS 变量 | — | `styles.css` 单文件 2401 行；**未用** Tailwind / CSS-in-JS |
| 图表 | 手写 SVG | — | 遗忘曲线（`MindPanel`）、记忆关系图（`MemoryPanel`），配合 `ResizeObserver` 按 CSS 像素绘制 |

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
| 版本控制 | 未 `git init` | 项目目录尚未纳入 git |

产物尺寸：二进制 17.1 MB，其中内嵌前端 1.1 MB（JS 1.0 MB / gzip 336 KB + CSS 32 KB）。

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
- 5xx/429 重试 3 次，退避 `attempt² × 800ms`；4xx 立即失败不重试。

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
| `messages` | 消息 | `thought`（内心独白）、`tools_json`、`mood_json`、`seq`、`tokens_in/out`、`proactive` |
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

26 个端点，全部在 `internal/server/routes.go` 注册（Go 1.22+ 方法+路径模式）：

```
GET    /api/health
GET/PUT /api/config              POST /api/config/test
GET/POST /api/sessions           GET/PATCH/DELETE /api/sessions/{id}
POST   /api/chat                 字段名是 message（不是 content）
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

---

## 8. 测试

80 个测试函数（config 8 / e2e 11 / memory 13 / llm 10 / mind 11 / store 9 / agent 18），分层：

| 层 | 位置 | 说明 |
|---|---|---|
| 单元 | `internal/{memory,mind,llm,config}` | 分词、BM25、融合、遗忘曲线、状态机、协议适配 |
| 集成 | `internal/agent` | 用 `httptest` 起假 LLM（SSE 假流），跑真 `Turn` |
| 端到端 | `internal/e2e` | 假 LLM + 真 HTTP + 真 WebSocket + 真 SQLite |
| 数据修复 | `internal/store/repair_test.go` | 碎片粘合、时间线重排、幂等性 |

端到端覆盖了 11 个场景，包括：完整对话+记忆写入、错误处理、持久化、内嵌前端可服务、
API 路由存在性、**空切片必须序列化成 `[]`**、SPA 回退、请求体上限、状态补丁、
主动开口、**WebSocket 穿过中间件升级**。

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
| 前端分包 | 单包 1.05 MB（gzip 336 KB） | 主要体积来自 antd；需要时用 `manualChunks` 拆 |
| 向量索引 | 暴力遍历 `map` 逐个算余弦 | 语料 < 10⁵ 时可接受；再大需 HNSW/IVF |
| Anthropic thinking | 只有代码路径，未真实联调 | 目前主力端点走 OpenAI 兼容协议 |
| git | 未初始化仓库 | — |
| `internal/agent/tools.go` 的 `fetch` | 有 SSRF 防护（拒私网/回环/链路本地） | 但无出站限速 |

---

## 10. 部署与运行

```bash
# 构建（前后端一体）
make build                    # → bin/jarvis（17 MB，单文件）

# 运行
./bin/jarvis -addr 0.0.0.0:8080
# 开发：Vite 5173 + Go 8080，已配 /api 与 /ws 代理
# 容器：docker build -t jarvis . && docker run -p 8080:8080 -v $PWD/data:/data jarvis
```

配置优先级：`-config` 显式路径 → `config.yaml` → `config.local.yaml` → 默认值，
环境变量（`JARVIS_*`，兼容 `OPENAI_*` / `ANTHROPIC_*`）叠加在最上层。
界面里改的配置写入 `config.local.yaml`（`JARVIS_CONFIG` 可改），与启动配置分离，
保证环境变量仍是最高优先级。

数据目录只有 `jarvis.db` + WAL/SHM，备份即拷文件。
