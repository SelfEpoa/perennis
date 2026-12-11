# 开发记录

记录实现过程中的关键决策和踩到的坑，供后续维护者参考。

## 中文检索：为什么不用分词词典

个人记忆库通常只有几百到几千条。在这个量级上：

1. 主流中文分词器（jieba/THULAC）会引入词典依赖和 ~50MB 体积；
2. 分词错误在短查询上的破坏性远大于收益（「猫叫什么名字」可能被切成「猫叫/什么/名字」）；
3. BM25 的 IDF 在 n < 1000 时极不稳定——「叫」「名」这类高频字在 4 篇文档里
   出现 1 次还是 4 次，统计上没有区别，结果实词和虚词获得相同权重。

**最终方案**：单字 + 二元组切分，配合内置汉字字频先验表做 IDF 平滑。

```
df_effective = n·prior·w + df_observed·(1-w),  w = 1/(1 + n/40)
```

语料越小越信任先验，越大越信任观测。字频排名同时用于两处：
计算 IDF，以及判定哪些是功能字（无检索鉴别力）。

实测效果：在 4 条文档的小语料上，「猫叫什么名字」能正确排序到关于猫的记忆。

## 检索融合：为什么放弃纯 RRF

初版用 RRF（Reciprocal Rank Fusion）融合 BM25 / 向量 / 实体三路召回。
问题在于 **RRF 只看名次，丢弃绝对分数**。

在「猫叫什么名字」这个查询上：
- doc2（关于猫）BM25 = 3.26
- doc3（关于牙医）BM25 = 2.60

RRF 会把这两者的差距抹平成 1/61 vs 1/62。再叠加一个只给出 0.05 噪声分数的
哈希向量通道（rank 1），doc3 就被顶到了第一位。

**修正**：
1. 向量通道加**置信度闸门**——最高分低于阈值（哈希 0.22 / 真模型 0.30）时整路丢弃；
2. 改成通道内 max 归一化 + 权重求和，保留通道内分数比例（BM25 额外做 sqrt 压长尾）；
3. 再加一层**信息量加权的内容词覆盖度**（用 `-log P(token)` 作为权重），
   作为乘性精度信号。

## 遗忘曲线：稳定性必须对重要度取指数

线性版本 `S = 0.6 + 1.15·access + 2.2·importance` 有一个致命缺陷：
一条 30 天前、重要度 0.3 的记忆，和一条重要度 0.95 的人生大事，
会以同一个数量级的速率衰减。

改为 `S = 2.3·e^{3.6·importance} + 2.5·access + 6·emotional` 后，
重要度 0.95 的记忆稳定性是 0.3 的 **35 倍**，符合"闪光灯记忆"（Brown & Kulik, 1977）的直觉。

## 图扩散：必须是真的两跳

初版 `spread` 只做了「查询实体 → 记忆」一跳，测「妹妹最近怎么样」时
找不回「妹妹在准备考研」——因为后者不含"妹妹"这个词。

修正是记忆-实体二部图上的**两跳游走**：

```
查询 → 实体A → 记忆M1 → M1 的共现实体B → B 关联的记忆M2
```

同时 `Remember` 时要支持外部传入实体（模型从对话里抽的），
否则中文人名、项目名靠规则完全抽不出来，整条图通道对它们失效。

## 情绪模型：带惯性的增量

直接叠加 emotion_delta 会导致单轮刷爆（模型给 0.8 的 valence delta，
聊三句就变成狂喜）。加入惯性因子：

```
inertia = 1 - 0.55·|current|
next = clamp(current + delta·salience·inertia, -1, 1)
```

已有情绪越强，同向增量越难推动。符合心理学上的情绪惯性。

## 长对话：摘要必须与"洞察"分开

最初 `sessions.summary` 被记忆巩固的产出占用，导致主模型把
「他是个重视真实胜过讨喜的人」当成"刚才说的话"读进上下文。

拆成两条路径后的语义：
- `sessions.summary` = **这段对话的滚动梗概**（供上下文压缩）
- 巩固产出的洞察 = **reflection 类型的记忆**（通过检索自然回到上下文）

摘要用递归压缩（MemGPT 思路）：每次只压「最近 12 条之前」的部分，
输出接在旧摘要后，长度 O(1)，覆盖 O(n)。

## SPA 与 API 的路由隔离

`mux.Handle("/", spa)` 在 Go 1.22+ 有个陷阱：任何没有精确匹配的路径
（包括方法不匹配的 API、拼错的 API）都会落到 `/`，返回 200 + HTML。
客户端 `JSON.parse` 失败但 HTTP 状态是 200，排查成本极高。

解决：`spaGuard` 把 `/api/*` 和 `/ws*` 的未匹配请求拦下来返回 JSON 404。

## 降级策略

模型不可用时必须"还能说话"，而不是白屏：

| 环节 | 降级行为 |
|---|---|
| 认知评估 | 规则版 `HeuristicAppraisal`（关键词 + 长度） |
| 记忆编码 | 规则抽取用户自述，写入 episodic |
| 向量检索 | 内置哈希向量（字 n-gram 哈希投影） |
| 生成失败 | 错误翻译成人话（"我连不上模型服务"）而不是堆栈 |
| embedding 接口 | 失败时单条退化为本地哈希向量，写入不中断 |

## WebSocket 恒 500：包装 ResponseWriter 必须透传 Hijacker

`logging` 中间件把 `http.ResponseWriter` 包进 `statusWriter` 以记录状态码。
HTTP 接口全部正常，但前端始终显示「已断开」，服务端日志是 `GET /ws → 500`。

原因：`websocket.Upgrader.Upgrade` 内部会对 `w` 做 `http.Hijacker` 断言。
被包装后的 `statusWriter` 只实现了 `Header/Write/WriteHeader`，断言失败即 500。
`httptest` 的 HTTP 测试全绿——因为没有一个测试走过 WebSocket 握手。

修的是包装器本身（而不是把 `/ws` 挪出中间件）：

```go
func (s *statusWriter) Hijack() (net.Conn, *bufio.ReadWriter, error) { ... }
func (s *statusWriter) Flush()                                       { ... }
func (s *statusWriter) Unwrap() http.ResponseWriter                  { return s.ResponseWriter }
```

教训：**包装 `ResponseWriter` 时必须补齐 Hijacker / Flusher / Unwrap**，
否则流式（SSE 不 flush 会被缓冲）与协议升级（WS）会静默失效。
补了 `TestWebSocketUpgradeThroughMiddleware`，走真实握手并且断言状态码 101。

## 自适应：三个真实踩到的坑

**1. 收回侧栏后导航图标全没了。**
折叠样式写的是 `.app.collapsed .nav-btn span { display: none }`，
而 antd 的图标本身就是 `<span class="anticon">`，一起被隐藏了。
给文字单独加 `.nav-label` 类，选择器不再误伤图标。

**2. 移动端抽屉里「已连接」和关系阶段挤成一坨。**
抽屉内要覆盖折叠态的 `display: none`，最初用了 `display: initial`。
但 `initial` 是「属性初始值」`inline`，不是「原本的值」——原本是 `flex` 的
`.stat-line` 被改成 `block`，`justify-content: space-between` 直接失效。
正确写法是 `display: revert`。

**3. SVG 图表在手机上字号被缩到看不清。**
原先用固定 `viewBox="0 0 1000 460"` + `width:100%`，窄屏时整个坐标系等比缩小，
10px 的字变成 3px。改为用 `ResizeObserver` 实测容器 CSS 像素，
把实测宽高直接作为 `viewBox`，图形与文字都按真实像素绘制；
力导向图的节点坐标、拖拽换算、边界钳制也统一到这套像素上，
容器尺寸变化时把节点夹回可视区内。

另外：`100vh` 在移动端会被地址栏吃掉一截，统一改用 `100dvh` 并给底部加
`env(safe-area-inset-bottom)`；软键盘弹出靠 `visualViewport` 的 resize 事件
重新贴底；输入框最大高度取 `min(180px, 32vh)`，横屏时不会占满整屏。

## 界面验证方式

没有浏览器的情况下只能靠类型检查，这轮装了 chromium + CDP 脚本，真正渲染并断言：

- 9 种视口 × 4 个面板 = 36 组，逐组检测 `documentElement` 横向溢出与子元素越界，
  全部为 0（`overflowX` / 越界元素两类断言）；
- 侧栏展开 / 折叠 / 移动端抽屉三种形态分别截图确认；
- 真实交互：输入 → 发送 → 看到思考中状态 → 消息从 6 条变 9 条 → 输入框清空、无错误提示；
- 长会话滚动：`scrollHeight 778 / clientHeight 286` 时向上翻阅出现「回到最新」，
  点击后距底归 0。

## 对话界面重做：三个"看起来只是丑"其实是 bug 的问题

用户反馈「用户输入与模型输出不对齐、看不到推理过程和工具调用」。拆开来是三件事：

**1. 遗忘曲线点开就黑屏（真 bug）。**
空库时 `/api/memories/decay` 返回 `{"points":null,"will_archive":0}`——
Go 的 nil slice 序列化成 JSON `null`，前端 `data.points.length` 直接抛
`TypeError: Cannot read properties of null (reading 'length')`。
React 18 在渲染期异常时会卸载整棵树，于是整页空白，不只是那个标签页。

三处一起修：
- 后端 `Decay` 初始化成 `Points: []DecayPoint{}`（`GraphData` 早就有这个兜底，decay 漏了）；
- 路由层再兜一层 nil → `[]`；
- 前端 `api.memoryDecay()` 把 `points ?? []` 归一化，`DecayView` 改用 `?.length`；
- 加 `ErrorBoundary`，任何面板渲染异常都只崩那一块并给出「重试 / 刷新」。

回归测试：`TestDecayEmptyReturnsEmptySlice`（断言 JSON 里不能出现 `"points":null`）
和 e2e 的 `TestAPINullSlicesAreArrays`（把所有集合型字段扫一遍找 null）。

**2. 推理过程刷新后就没了。**
`agent.think()` 的收尾独白「（这一轮用了 x）」是在 `AppendMessage` **之后**才产生的，
所以它只存在于 WS 实时流里，落库的 `thought` 里没有；`done` 事件也不带 `thought`，
导致消息刚生成时前端拿不到推理过程。
修法：把收尾 think 提到落库之前，并给 `DoneEvent` 加 `thought` / `tools` 字段。

工具调用同样只有实时流（`tool` 事件），刷新即失。给 `messages` 表加 `tools_json` 列
（`migrate` 里用 `PRAGMA table_info` + `ALTER TABLE` 幂等补列，老库无损升级），
`generate()` 顺手把 `[]ToolEvent` 返回上来一并落库。

**3. done 之后界面永远停在「思考中」。**
`postTurn` 是后台 goroutine，它在 done 之后仍会发 `think("memory"…)` / `think("consolidate"…)`。
前端 `case 'think'` 无条件 `thinking: true`，于是刚结束的对话立刻又长出一条空的「思考中」轮次，
而且骨架屏常驻。修法：前端在 `thinking || draft` 之外丢弃 think/reasoning/tool/recall 事件
（后台那部分内心活动本来也不属于这一轮对话）。

## 对话排版：为什么助手消息不做气泡

参照 ChatGPT / Claude 的实际做法，而不是「两个气泡左右对称」：

- **用户**靠右、带渐变气泡、不显示头像——用户知道自己说了什么，头像纯属噪音；
- **助手**用 `grid-template-columns: 26px 1fr` 的窄头像 + 占满剩余宽度、**左对齐**的正文。
  助手内容经常是列表、代码块、表格，塞进气泡会被压成一条窄柱子；
- 只有「正在生成的那一条」用骨架线 + 光标，生成完就换成正常正文；
- 推理过程/工具调用做成**可折叠块**：实时态默认展开（用户想知道它在干嘛），
  历史态默认收起（不喧宾夺主），标题上带「N 步 / N 次工具」的计数。

顺手接了 `react-markdown` + `remark-gfm`（代码块带语言标签与复制按钮、表格横向滚动、
行内代码、链接新窗口打开）。包体从 877KB 涨到 1.05MB，可接受；后续要做分包另说。

没有用「先卷后流式」这种小技巧让首字更快——那是假的，先把排版做对。

## 走查补记：三处只在真机上才看得见的排版瑕疵

功能对上之后，我把截图放大逐块看了一遍（不是「看着差不多」），
发现三个都是**几何**问题，靠类型检查永远发现不了：

**1. 原生推理被拆成一排「推理」。**
`parseThought` 逐行解析，模型的 `reasoning_content` 是连续多行文本，结果每一行都变成
一个独立步骤，标题写着「8 步」其实只有 3 件事。修法是在同 stage 的相邻行之间合并，
而不是每行克隆一个节点；`trace-text` 补 `white-space: pre-wrap`，合并后换行才生效。
实时流更严重——它是**字符级**增量，不合并会变成几百行。

**2. 输入框上方那条半截字。**
`chat-wrap` 是滚动容器，最后一个元素被输入框裁在半高处，露出一半字形。
原来的 `.composer` 渐变只覆盖它自己，管不到上面。加 `.composer::before` 一条 30px 的
向上渐隐。不能用 `mask` 盖在 `.chat-wrap` 上——「回到最新」按钮是它的子节点，会被一起淡掉。

**3. 手机端「回到最新」压住气泡。**
不是样式问题，是取景：向上翻阅时按钮本来就该出现。文档截图改成滚到底再拍。

另外核对了一个假 bug：`decaycheck.mjs` 一度报 `no-tab`，排查后是脚本用
`.ant-tabs-tab` 找标签、而当前面板还没渲染出来，加了导航+等待就正常——
**黑屏本身**（空库 `points:null`）在第一轮已经修掉，这次四个视口 × 空库/有数据全部通过。

验证留档：`/tmp/uiview/e2e.mjs`（真发消息 + 量两侧右边距 + 刷新后推理块仍在）、
`check.mjs`（17 视口 × 4 面板 = 68 项）、`decaycheck.mjs`（4 视口 × 记忆面板）。

## 推理在流式时是顺的、刷新后变成竖排

用户在 8080 上用了两轮之后报了两件事，第二条是本节。

**现象**：推理内容生成时是一条顺下来的，点开历史 / 刷新之后变成一排竖着的碎片，
每行只有几个字（真实库里 46 行、平均每行 8.0 字，比如 `用户 / 问我 / 有哪些 function /
calling。我可以直接 /…`）。

**根因**：`generate()` 把流式 `reasoning_content` 的**每个字符增量**都当成一条独立记录
`append` 进 `thoughts`，落库时 `strings.Join(thoughts, "\n")`。实时界面看的是拼接后的
字符串，所以正常；只有重新读库才暴露。顺带还发现两个同源问题：

1. 推理单独存一个数组、落库时拼在最前面，所以库里顺序是「推理 → 体会 → 回想」——
   时间线是倒的，真实发生顺序是「体会 → 回想 → 推理」；
2. 工具轮里推理发生在工具调用之前，拼在最前面就完全丢了位置信息。

**修法**：

- `generate()` 内部用 `roundReasoning` 整段累积一轮的增量，一轮结束才
  `JoinThoughtFragments(trim(...))` 后 `recordInner("reasoning", s)`；
  `generate` 不再返回 thoughts（签名改为 `(content, usage, toolLog, err)`）。
- 新增 `recordInner`：只写本回合的独白缓冲、不广播。`think` = `recordInner` + `send`。
  这样推理和 `[appraisal]` / `[recall]` 进的是**同一条按时间排序的缓冲**，
  落库顺序就是真实发生顺序。推理不再重复发一遍 WS（流式已经逐字发过）。
- `internal/store/repair.go`：`JoinThoughtFragments` 按「这句话讲完了吗」判断 token
  边界换行能不能粘回去，而不是按行长猜；保留模型自己写的分段与全部 `[stage]` 行。
  判据三条：行尾有句子终结符 → 认为是分段；下一行以标点 / 右括号开头 → 必然是延续；
  否则合并。引号 / 右括号结尾要先剥掉再判（`evening ("` 不算讲完，`。”` 算讲完）。
- 粘合时的空格只认**原始行有没有前导空格**：单词边界断行空格留在行首（`from` +
  ` context`），单词内部被切开两边都没空格（`need` + `led` → `needled`）。
  早期版本按「两边都是字母就补空格」猜，把 `needled` 粘成了 `need led`。
- `reorderLegacyThought`：旧格式的无标签推理块搬到第一个 `[tool]`/`[done]` 之前，
  并补 `[reasoning]` 前缀（不补的话前端会把它当成上一条 stage 的续行）。
  没有 `[done]` 的早期数据，只要剩余行全是 stage 行也搬。
- `RepairThoughtFragments` 幂等，靠 kv 标记只跑一次，`store.Open()` 里调用，失败只 log。

**前端配套**：`parseThought` 里「不以 `[stage]` 开头」的行一律并进上一条（含换行），
而不是只并进 `reasoning`——因为模型原生推理自己就带换行，一条记录内部有多行。

**数据修复**：真实库先备份（`/tmp/jarvis.db.bak*`）。v2 那次修复本身有 bug（吞空格），
已粘合的文本无法还原，所以从修复前的原始碎片（`/tmp/rec2`）按当前算法整条重算写回；
11 条历史消息全部变为「体会 → 回想 → 推理 → 工具 → 完成」，推理单条、保留模型分段，
平均行长 8 字 → 30~68 字。

**回归测试**：`TestReasoningStreamedPerRuneIsStoredAsOneParagraph`（mock 按**字符级**下发
reasoning，回退修复时必须 FAIL）、`internal/store/repair_test.go` 六个子测试
（碎片粘合、正常文本不动、英文空格、单词内部、时间线重排、新格式不动）。

## 对话两侧空白：不是 padding，是 max-width 太小

1937px 视口下内容只占 52.6%，两侧各空 400+。`--chat-max` 原本封顶 960px，
对聊天 UI 这个上限太小（聊天不像文章，不需要 45 字以内的窄栏）。

改为 `clamp(620px, 82vw, 1000px)`，≥1600px 断点 1200px，≤1280px 用 840px；
`.ai-body` 字号 `clamp(14px, 0.55vw + 11px, 16.5px)`，容器变宽时字号跟着抬，
否则 1100px 行宽会突破 67 字。

CDP 实测填充率（`/tmp/uiview/measure.mjs`）：1937px 52.6% → **71.7%**、
1440px 73.1% → **85.0%**、1280px 74.8% → **82.7%**；每行 67 / 55 / 24 字，
在中文舒适区间内。
