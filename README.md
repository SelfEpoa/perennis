# 贾维斯 · Jarvis

> 一个**有记忆、有情绪、会自己思考**的数字人 Agent。
>
> 不是「调用一次补全接口」，而是**一个持续存在的存在**：它记得你上周说的项目，会因为你的语气改变心情，会在安静很久之后主动问你一句。

```
Go 1.23  ·  React 18 + Vite + antd  ·  SQLite  ·  OpenAI / Anthropic 双协议
```

---

## 快速开始

### 1. 编译

```bash
make build          # 会自动安装前端依赖、构建前端、编译并内嵌
# 或者分步：
cd web && npm install && npm run build && cd ..
go build -o bin/jarvis ./cmd/jarvis
```

### 2. 配置模型

两种方式，任选其一：

**A. 网页里配置（最简单）**

启动后打开 http://127.0.0.1:8080 → 点「设置」→ 选协议、填地址、填 API Key → 保存。
配置会写入 `config.local.yaml`，立即生效。

**B. 环境变量**

```bash
# OpenAI 兼容（OpenAI / DeepSeek / Kimi / 通义 / Ollama / vLLM / OneAPI…）
export JARVIS_BASE_URL=https://api.deepseek.com/v1
export JARVIS_API_KEY=sk-xxxx
export JARVIS_MODEL=deepseek-chat
export JARVIS_PROTOCOL=openai

# 或者 Anthropic
export JARVIS_PROTOCOL=anthropic
export JARVIS_BASE_URL=https://api.anthropic.com
export JARVIS_API_KEY=sk-ant-xxxx
export JARVIS_MODEL=claude-sonnet-4-20250514

# 也可以直接沿用官方变量名
export OPENAI_API_KEY=sk-xxxx
export ANTHROPIC_API_KEY=sk-ant-xxxx
```

**C. 配置文件**

```bash
cp config.example.yaml config.yaml
# 编辑 config.yaml
```

### 3. 运行

```bash
./bin/jarvis
# 打开 http://127.0.0.1:8080
```

### 4. 开发模式

```bash
# 终端 1
go run ./cmd/jarvis -addr 127.0.0.1:8080

# 终端 2
cd web && npm run dev
# 打开 http://127.0.0.1:5173 （已配好 /api 与 /ws 代理）
```

### 5. Docker

```bash
docker build -t jarvis .
docker run -d -p 8080:8080 \
  -e JARVIS_API_KEY=sk-xxxx \
  -e JARVIS_BASE_URL=https://api.openai.com/v1 \
  -e JARVIS_MODEL=gpt-4o \
  -v $PWD/data:/data \
  jarvis
```

---

## 它和普通 Chat 有什么不同

普通 Chat：`f(prompt) → text`，每次都是第一次见面。

贾维斯：`f(prompt, self, memory, mood, relationship) → (thought, text, state')`

具体体现在四个层面：

### 1. 记忆是连续的

| 层 | 内容 | 生命周期 |
|---|---|---|
| 工作记忆 | 当前上下文里最相关的 8~16 条记忆 | 单轮 |
| 情景记忆 | 发生过的事（“他熬夜到 3 点说项目上线了”） | 长期，按遗忘曲线衰减 |
| 语义记忆 | 事实与偏好（“他喜欢不加糖的黑咖啡”） | 长期，几乎不衰减 |
| 反思记忆 | 从多条事件中提炼的规律 | 长期，越高层越稳定 |
| 身份记忆 | “我是谁”——名字、说话方式、自我叙述 | 长期，重要度接近 1 |
| 目标记忆 | 他想做的事、在追的项目 | 长期，完成后可归档 |
| 方法记忆 | 做成一件事的具体做法（可复用） | 长期，中等重要度 |
| 实体图 | 人、项目、地点的关系网络 | 永久 |

- **混合检索**：BM25（带中文字频先验）+ 向量 + 实体链接，三路校准分数融合
- **图扩散**：问「妹妹最近怎么样」能顺带想起「妹妹在准备考研」——两跳联想
- **自动去重**：同一件事说三遍不会变成三条记忆，而是被"复述强化"
- **遗忘曲线**：`retention = exp(-天数/稳定性)`，稳定性随重要度指数增长
- **巩固**：每 N 轮让模型回顾记忆，提炼洞察、合并冗余、遗忘过时

### 2. 它有内在状态

**情绪（PAD 三维模型）**：愉悦 / 唤醒 / 掌控。每轮对话先做一次认知评价（OCC 理论）——不是给消息打标签，而是判断"这件事对我意味着什么"——再据此移动情绪坐标。情绪随时间回归人格基线，也会直接改变说话方式：高唤醒时句子更短，低愉悦时少开玩笑。

**人格（大五 OCEAN + CAPS）**：不是固定人设，而是一个会极慢漂移的向量。每次被真诚对待或被冒犯，都往某个方向推 0.3%。用久了，它会"越长越像"这段关系塑造出的样子。

**关系（四维）**：信任 / 亲密 / 尊重 / 熟悉。称呼、语气、主动性阈值都由它决定——陌生时保持距离感，亲密后可以有不客气的坦率，信任够高才会主动提起你过去说过的事。

### 3. 它会自己开口

在你沉默足够久之后（默认 3 小时），它会检查：
- 有没有你提过但没下文的计划
- 有没有重要性很高、值得关心的记忆
- 距离上次联系多久了
- 关系够不够近、现在是几点、今天已经主动几次了

然后主动说一句。有配额和冷却时间，不会刷屏。

### 4. 你能看见它在想什么

每一轮都会通过 WebSocket 推送完整的内心活动：

```
[体会] 他不是在问技术问题，他是在确认我还在
[回想] 想起了 3 件事，最清晰的是：用户在做一个人工智能助手项目
[情绪] 心情往上走了，对局面更有把握
[工具] calculate({"expression":"6*7"}) → 42
```

「内在」面板还能看到人格演化曲线、PAD 情绪坐标、关系向量随时间的变动。

---

## 界面

| 面板 | 说明 |
|---|---|
| **对话** | 流式输出 + 可折叠的推理过程 + 工具调用卡片 + 分享卡片 + 文档预览 |
| **内在** | 大五人格、PAD 情绪坐标、关系向量、演化折线图、表达基调 |
| **记忆** | 全部记忆浏览/编辑/置顶/归档、语义检索、实体关系图（可拖拽）、遗忘曲线 |
| **设置** | 两列布局：左列模型协议与凭据，右列人格基底 / 主动性 / 工具开关 |

### 对话

![对话](docs/screenshots/chat.png)

对话区按主流 agent（ChatGPT / Claude）的方式排布：

- **用户消息靠右**，带渐变气泡、不显示头像——你自己说过什么，不需要头像提示；
- **助手消息在左**，只有一枚 26px 的头像，正文**占满剩余宽度并左对齐**。
  不做“左右两个气泡”：回复里常有列表、代码块、表格，塞进气泡会被压成一根窄柱；
- **推理过程可折叠**：实时生成时默认展开（带「N 步 / N 次工具」计数），历史消息默认收起。
  思考内容、工具调用、参数与返回值都落在时间线里，而不是弹一个一闪而过的角落标签；
- **工具调用卡片**展示“检索记忆 / 写入记忆 / 计算…”这类人话名称 + 原始工具名，
  点开看参数（格式化 JSON）与返回；完成 / 运行中 / 失败三态有颜色区分；
- **Markdown 渲染**：标题、列表、表格、引用、行内代码，代码块带语言标签和一键复制；
- 生成中显示骨架线与光标，结束即换成正常正文；每条回复悬停可复制。

推理过程与工具轨迹都**持久化**（`messages.thought` / `messages.tools_json`），
刷新页面后仍能看到当时是怎么想的、调了什么工具。

### 推理与工具

`bash` 是真执行而不是模拟：命令在服务端 shell 里跑，stdout / stderr / 退出码回填到
工具卡片，超时会杀掉进程并保留已产生的输出。

![推理过程与工具调用](docs/screenshots/reasoning.png)

![bash 与 share 的参数和返回](docs/screenshots/tool-call.png)

### 分享与预览

模型可以主动把产物交到你手里——视频、音频、PDF、Word、网页、图片都行。
卡片里直接播放或打开，中介文件复制到 `data/uploads/`，默认不会暴露服务器路径。

![多格式分享卡片](docs/screenshots/share-cards.png)

点开预览：Word / PDF / 图片 / 音视频走各自的渲染器，表格与纯文本走通用表格视图，
支持 75% / 100% / 125% / 150% 缩放（用 CSS `zoom`，会参与布局，容器内滚动而不是溢出裁切）。
预览形态由模型在 `share.preview` 里显式指定，前端再按扩展名 / MIME / 内容嗅探兜底——
因为导出的 `.xls` 常常其实是 HTML 表格、`.log` 可能是 JSON，模型读过内容比扩展名可靠。

<p align="center">
  <img src="docs/screenshots/preview-docx.png" width="49%" />
  <img src="docs/screenshots/preview-xlsx.png" width="49%" />
</p>

网页预览是可以**真点**的：iframe 只给 `allow-scripts`（不给 `allow-same-origin`，
两者共存等于没沙箱），所以网页里的脚本、表单、弹窗都能用，但它读不到本站的
cookie / localStorage / DOM。工具栏有「允许脚本」开关，拿不准时可以关掉回到纯静态渲染。

![网页预览](docs/screenshots/preview-html.png)

### 内在与记忆

<p align="center">
  <img src="docs/screenshots/mind.png" width="49%" />
  <img src="docs/screenshots/memory.png" width="49%" />
</p>

记忆面板顶部是四个指标：活跃记忆（附归档数）、知识实体（附关系数）、
记忆链接（语义相近自动连线）、平均重要度（附各类型分布）。
标签页按类型分：全部 / 情景 / 语义 / 程序 / 反思 / 身份 / 目标，
另有「关联图」与「遗忘曲线」两个视图；「含已归档」是勾选框不是标签页
（归档是软删除，可恢复）。记忆支持语义检索、置顶、编辑、归档。

![记忆列表](docs/screenshots/memory-list.png)

### 设置

两列排布：左列是模型端点（协议、base_url、模型、Key、推理控件、测试连接），
右列是人格基底、主动性配额、工具开关与当前生效的 shell。
推理控件的形状由该端点自己的协议决定：OpenAI 只有 `reasoning_effort`，
Anthropic 是 `thinking_mode` / `anthropic_effort` / `thinking_budget` 三旋钮。

![设置](docs/screenshots/settings.png)

![工具与人格设置](docs/screenshots/settings-tools.png)

### 屏幕自适应

界面从 **320px 手机**到 **4K 显示器**都是同一套代码，没有单独的移动端版本：

- **尺寸用 `clamp()` 连续变化**，而不是靠断点硬切。字号、边距、内容宽度随视口平滑过渡，不会在某个像素宽度上突变。
- **只有两个结构断点**：`860px` 以下侧栏变成抽屉（带遮罩、`Esc` 语义的遮罩点击关闭），`1280px` 以上对话区放宽；超出 1600px 时进一步加宽，避免超宽屏上文字被拉成一整行。
- **桌面侧栏可折叠成 68px 图标条**，选择记在 `localStorage`，刷新后保持。折叠态下会话显示首字母圆片、状态灯收成一个点。
- **高度用 `100dvh`**，兼容移动端浏览器地址栏伸缩；输入框、按钮、面板内边距都带 `env(safe-area-inset-bottom)`，iPhone 底部横条不会挡住发送键。
- **软键盘处理**：监听 `window.visualViewport` 的 resize，键盘弹出后仍贴底；输入框最大高度取 `min(180px, 32vh)`，横屏时不会占满整屏。
- **向上翻阅不被打断**：只有用户本来就在底部时才自动跟随新内容，翻到上面后右下角出现「回到最新」按钮。
- **图表按 CSS 像素绘制**：折线图与记忆关系图的 `viewBox` 由 `ResizeObserver` 实测的容器宽高决定，窄屏不会被整体缩小到字号看不清；力导向图的节点坐标与拖拽换算也用同一套像素，容器尺寸变化时节点自动夹回可视区。
- **尊重系统偏好**：`prefers-reduced-motion: reduce` 下关闭呼吸、旋转、逐条淡入等所有循环动画。
- 触屏设备去掉 hover 粘滞高亮；标签页在窄屏改为横向滑动，不依赖 antd 的「更多」下拉。

<p align="center">
  <img src="docs/screenshots/mobile.png" width="46%" />
</p>

---

## 内置工具

模型可以自主调用：

| 工具 | 作用 |
|---|---|
| `recall` | 主动检索长期记忆 |
| `remember` | 显式写入一条重要记忆 |
| `forget` | 归档过时/错误的记忆 |
| `now` | 精确时间 + 距上次对话的间隔 |
| `calculate` | 精确数学计算（递归下降求值器） |
| `fetch` | 抓取网页正文（含 SSRF 防护） |
| `memory_stats` | 查看自己记忆库的规模与构成 |
| `bash` | 在用户终端里真跑一条命令（stdout / stderr / 退出码，超时可杀） |
| `share` | 主动交付产物：图片 / 音频 / 视频 / 文件 / 网页，可指定预览方式 |
| `see_image` / `hear_audio` / `watch_video` | 把图片 / 音频 / 视频真正读进上下文（模型需支持对应模态） |

---

## 架构

```
cmd/jarvis              入口
internal/config         YAML + ENV 配置
internal/llm            OpenAI / Anthropic 双协议适配（流式 + 工具调用 + 向量）
internal/store          SQLite（modernc.org/sqlite，纯 Go，无 CGO）
internal/memory         编码 / 混合检索 / 遗忘 / 巩固 / 图扩散
internal/mind           人格 / 情绪 / 关系状态机 + 认知评价
internal/agent          认知循环 / 提示词 / 工具 / 反思 / 主动调度
internal/server         HTTP API + WebSocket + 内嵌前端
internal/e2e            端到端测试（假 LLM，真全链路）
web                     Vite + React + antd 前端
docs/DESIGN.md          设计文档与参考文献
```

**一轮对话的数据流**：

```
浏览器 ──HTTP──► /api/chat ──► agent.Turn
                                  │
浏览器 ◄──WS────                        ├─► mind.Appraise (小模型)   → think / appraisal 事件
                                  ├─► memory.Retrieve             → recall 事件
                                  ├─► llm.Stream + tool loop      → token / tool 事件
                                  ├─► memory.Encode (小模型)       → 后台写入
                                  └─► mind.Save + 定期巩固         → state 事件
```

完全无 CGO，单二进制，跨平台交叉编译。

---

## 测试

```bash
make test          # 全部
go test ./... -count=1

# 分层
go test ./internal/memory/    # BM25、RRF、遗忘曲线、图扩散、去重
go test ./internal/llm/       # 双协议流式解析、工具调用、错误重试
go test ./internal/mind/      # 情绪回归、关系演化、人格漂移
go test ./internal/agent/     # 认知循环、工具循环、降级
go test ./internal/e2e/       # HTTP → agent → 记忆 → 状态的完整链路
```

端到端测试用假 LLM 跑真实的 store / memory / mind / agent / server，
所以不需要任何 API Key 也能验证整条链路。

全量 **154 个测试函数**（agent 46 / llm 23 / shell 19 / memory 17 / e2e 12 / mind 11 /
config 10 / store 9 / server 7），`go vet` 与 `gofmt` 均无告警。

---

## 成本优化建议

- **配一个 fast 模型**：内心评估和记忆抽取每轮要调 2 次小模型 + 每 6 轮一次巩固。
  用 `deepseek-chat` 或 `gpt-4o-mini` 做 fast，主模型用大的，成本能降一个数量级：

  ```yaml
  chat:
    model: claude-sonnet-4-20250514
    protocol: anthropic
    base_url: https://api.anthropic.com
    api_key: sk-ant-xxx
  fast:
    protocol: openai
    base_url: https://api.deepseek.com/v1
    model: deepseek-chat
    api_key: sk-xxx
  ```

- **配 embedding**：不配也能跑（内置哈希向量），但配了语义召回会明显变好。
- 把 `memory.consolidate_every` 调到 10~20，减少巩固频率。

---

## 数据与隐私

- 所有数据在本机 `./data/jarvis.db`（SQLite）
- API Key 存在 `config.local.yaml`（权限 0600）或环境变量
- 没有任何遥测、没有外部上报
- 记忆可以随时在界面里编辑、删除、导出成 JSON

---

## 设计文档

`docs/DESIGN.md` 里有完整的设计推导与 16 篇参考文献，包括：

- Generative Agents (Park et al., UIST 2023)
- MemGPT (Packer et al., 2023)
- MemoryBank (Zhong et al., AAAI 2024)
- A-MEM (Xu et al., 2025)
- HippoRAG (Gutiérrez et al., NeurIPS 2024)
- Reflexion (Shinn et al., 2023)
- 以及 PAD 情绪模型、OCC 认知评价理论、大五人格、互补学习系统理论…

---

## 已知取舍

- **中文检索没有用分词词典**：靠「字 + 二元组 + 字频先验」。零依赖、可离线，
  在个人记忆这种小语料上实测比朴素字符匹配好很多；如果有词典会更好。
- **关系与人格变化很慢**（这是刻意的）：想快速看到差异，可以把
  `mind.UpdateRelationship` 和 `Drift` 的系数调大。
- **主动性只在服务运行时生效**：没有后台守护进程，关掉服务就不会主动说话了。

---

## 许可证

本项目采用 [MIT License](LICENSE) 开源。
