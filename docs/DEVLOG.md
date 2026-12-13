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

## 跑到很久之后「回复整体消失」：三个独立的根因

现象是同一句话的不同侧面：一轮对话跑了很久（配了 `max_retries: 200`、
`max_rounds: 150`），最后界面上那条回复不见了，或者只剩半句，刷新之后也没有。

拆开看是三个 bug 叠加，任何一个单独都能造成「回复不见」：

### 1. 落库用了已经被取消的 ctx

`/api/chat` 给整轮挂了超时/可取消的 ctx。超时或用户点停止的那一刻，
`ctx.Done()` 被关闭，而收尾的 `AppendMessage(ctx, reply)` 还在用同一个 ctx。
结果是一定会返回 `context canceled`，这一轮什么都不写。

**修法**：落库/改名/存状态统一用 `context.WithoutCancel(ctx)`（`writeCtx`）。
超时恰恰是最需要把「跑到哪了」写下来的时刻，用已取消的 ctx 去写库等同于没写。

### 2. 失败分支把已经流出去的正文丢掉

原来的错误分支直接用一句错误话术替换 `content`。但错误发生时模型可能已经
流式说出了几百字——用户屏幕上正看着它，一秒后整条消息被替换成「出错了」。
现在保留已产出的部分并追加中断说明：`partial + "（…这一轮中断了：…）"`；
只有 `partial` 为空时才整条换成错误话术。

### 3. 重试没有把 ctx 当硬边界，于是「看起来永远在跑」

`retryLoop` 只做 `1+MaxRetries` 次循环，循环里不看 ctx。配上 200 次重试、
每次几十秒超时，一轮就能跑上几个小时，用户以为卡死。
现在每次尝试**之前**先查 `ctx.Err()`，退避等待也 `select` 到 `ctx.Done()`；
被取消时返回「已尝试 N 次后取消」而不是继续埋头重试。
同时 4xx 不重试（鉴权错、参数错重试 200 次只会把额度打光）。

回归：`internal/llm/retry_test.go`（ctx 取消立刻停、4xx 不重试、退避可被取消）
与 `TestReasoningStreamedPerRuneIsStoredAsOneParagraph`（失败仍落库）。

## `panic: close of closed channel`：scheduler 的 Stop 必须是幂等的

保存设置会 `scheduler.Stop()` 一次再起一个新的，进程退出时 `main` 又停一次；
两个 `Scheduler` 值可能持有同一个 `stop` channel（旧 agent 的引用被复制过去），
于是第二次 `close` 直接 panic 把进程打死——日志里 03:48:10 那次就是这么没的。

**修法**：`stopOnce sync.Once` + `started atomic.Bool`。
`Start` 用 CAS 保证只起一个 loop（否则每次保存配置都多一个永不退出的协程，
它们还引用着旧 agent）；`Stop` 的 `close` 只执行一次，重复调用是安全的。

## 设置页两列布局：跟随开关必须放进同一个 Form

用户要「左 chat、右 fast，默认跟随」。第一版把右上的「使用主模型」开关放在
`<Form>` 外面（视觉上它在列头），看起来完全正常：点击后 `aria-checked` 变了、
文案也变了，但提交的 patch 里**没有 `fast_follow_chat`**。
因为 `Form.Item` 不在 `Form` 上下文里，值根本没进 form store。

**修法**：一整块（两列 + 右上开关 + 保存按钮上方所有字段）共用一个 `Form` 实例，
`Form.Item name="fast_follow_chat" valuePropName="checked" noStyle` 嵌在列头里。
CDP 实测：`switch.closest('form') !== null`，切换后 PUT 请求带 `fast_follow_chat`。

同一块里还去掉了「供应商预设」按钮：它会把协议/地址/模型一次性写进表单，
用户改到一半点了它，左列的推理控件形状会跟着跳（协议变了），
而且预设值往往不是用户真正要的端点。现在只留「协议」下拉。

## 关系图：挤，是因为 fit 只量了圆点

48 个实体 + 64 条关系塞进 1066×608 的视口，用户说「太挤了，想放大看某一项」。
两件事要一起做：**加缩放**，以及**修 fit 的测量口径**。

fit 原来只按节点圆点的 bbox 算可用空间，可名字画在圆点下方、明显更宽，
于是「圆点刚好填满」而左右两侧的名字被视口边缘切掉；缩到 60% 时底部一排名字
也一起被裁。现在 `measure(k)` 把**标签的屏幕宽度**算进 bbox（CJK 约 1em、
西文约 0.55em），并且因为字号是 `10/k`（屏幕尺寸恒定），预留量按屏幕像素给：
`padTop 46 / padBottom 34 / padX 26`，再迭代两次收敛 k。

交互补齐：

- 滚轮缩放，锚点是鼠标处（`zoomAt` 保证锚点世界坐标不动）；
  触控板捏合被浏览器翻成带 `ctrlKey` 的 wheel，同一套逻辑、系数单独调大；
- 工具条：缩小 / 放大 / 适配 / `1:1` / **对数刻度滑杆** / 百分比 / 展开成大图；
- 键盘：`+ -` 缩放、`0` 适配、`1` 原始比例、方向键平移（只在 svg 聚焦时生效）；
- 双击空白适配、双击节点把它放大到中间；
- 拉远只画骨架标签（按 mentions 门槛 + 屏幕空间碰撞剔除），放大后名字与关系标签
  自然浮出来——`KIND_TEXT` 给中文类型名，边标签随缩放显隐。

CDP 实测（1500×980，视口 1066×608，96 个圆点、48 实体）：

| 状态 | k | 标签数 | fillH | 越界节点 | 越界标签 | 压住工具条 |
|---|---|---|---|---|---|---|
| 打开自适应 | 0.57~0.61 | 25~28 | 91.3~97.6% | 0 | 0~1 | 0 |
| 滑杆拖到 ≈2× | 1.97 | 89 | 490% | 80 | 52 | 0 |
| 滑杆拖到 ≈0.39× | 0.39 | 5 | 31.2% | 0 | 0 | 0 |
| 拖到最右 | 6.00 | — | — | — | — | 0 |
| 拖到最左 | 0.12 | — | — | — | — | 0 |

滑杆是对数刻度：rail 104px 拖到 72% → `k=1.973`（目标 2.01）、30% → `0.391`、
0% → `0.12`、100% → `6`，百分比读数同步（197% / 39% / 12% / 600%）。
滚轮锚点漂移 `driftX=0.36px / driftY=1.39px`（8 格放大到 2.5× 后）。

早前的错误做法留档：滑杆一度用 `min=-2.12 / max=1.79` 的 log 空间算位置，
而 `ant-slider-rail` 的实际宽度是 104px、wrapper 也是 104px，拿错元素测量会让
「拖到 72%」落成 100%——**量之前先取 `.ant-slider-rail`，不是 `.ant-slider`**。

## bash 工具：结果在 `tools[]` 里，别去 `blocks` 找

新增 `internal/shell`（平台 shell 目录）+ `internal/agent/bash.go`（工具实现），
参考 pi-desktop 的 `host-core/src/tools/shell.rs`。要点：

- **只暴露稳定 id 的目录**，不接受任意可执行文件路径：Windows
  `windows-pwsh → windows-powershell → cmd → git-bash`，Unix `ash → bash → zsh → sh`；
- **每次执行前重探**（用户可能刚装完 pwsh，而进程已经跑了一小时）；
- 调用形式由 id 决定：PowerShell 走固定的非交互脚本，POSIX 走 `-lc`，
  cmd 走 `/D /Q /S /C + chcp 65001`；
- Unix 上探测「用户登录 shell 的 PATH」并**真的注入子进程**（`mergedEnv` 必须写
  `PATH=<login PATH>`），否则 nvm / homebrew / conda 装的命令找不到；
- 可执行位要真判断（Unix 看 `0111`，Windows 识别 Store 的 app execution alias）；
- 超时杀**整棵进程树**：独立进程组 + 自定义 `cmd.Cancel` + `killTree`，
  只杀直接子进程会让 `Wait` 卡住；
- 长输出超限时完整内容落盘到 `<data_dir>/bash-out/`，返回里带路径与全量字节数，
  模型可以直接 grep 那个文件（对齐 pi-desktop 的 spill 思路）。

**落库位置**：消息表把工具调用与结果存进 `tools_json`（前端读 `tools[]`），
正文存 `content`、附件存 `attachments_json`、分享存 `shares_json`；
只有喂给模型时才由 `buildHistory` 把这些折成 llm 的 `blocks`。
端到端断言写错位置会一直「看不到工具结果」——
`TestBashToolThroughChatAPI` 断言的是 `tools[]` 里有 `jarvis-bash-e2e`、`exit=5`、
`shell=`，走 `/api/chat` → 工具循环 → 真实进程 → 回填落库整条链路。

`/api/config` 现在回 `tool_shell`（配置）与 `tool_shell_effective` / `tool_shell_fallback`
（实际生效与是否降级），设置页那张卡显示「当前生效：ash (busybox / Alpine)」，
而不是只显示一个空下拉。

## 推理控件形状由端点自己的协议决定

`ReasoningFields` 按 `protocol` 分支：OpenAI 只有「推理级别」；Anthropic 三个旋钮
（思考模式 / 思考深度 / 思考预算）。这一条对**两列各算各的**：
右列（fast）用 `fast_protocol` 判断，不是看左列。

CDP 实测：把 fast 单独设成 openai 后，右列只剩「推理级别」，左列仍是四个控件；
fast 设成 anthropic 时右列四个都在。跟随模式下右列整体收起，只显示当前生效的
端点与地址（因为此时它没有自己的旋钮可配）。

总档位（左列「推理级别（总档位）」）是一个快捷方式：改它会把该端点的
推理级别 / 思考模式 / 预算 / 深度一次性推导出来，之后再单独微调。
`Normalize` 里预算要 ≥1024 且**小于本端点的 max_tokens**——用 Chat 的 max_tokens
去校 Fast 的预算，会把一个本来合法的预算清成 0。

## 跟随就是严格跟随（含预算）

`syncFast` 在 `FollowChat=true` 时整体 `c.Fast = c.Chat`，然后只把
温度 / 最大输出 / 超时 三个「辅助请求该有多轻」的值保留回 Fast。
早期版本还"贴心"地保留了 Fast 上残留的推理旋钮，于是界面显示「使用主模型」、
实际发出去的是上一次独立配置留下的 `low`——用户在界面上根本看不到这个值。

CDP + 后端实测：勾「使用主模型」保存后，`GET /api/config` 里 chat 与 fast 的
`protocol / base_url / model / reasoning_effort / thinking_mode / thinking_budget /
anthropic_effort / modalities` 逐字段相等，只有 `max_tokens(16384 vs 900)` 与
`temperature(0.85 vs 0.3)` 不同。反向验证也做了：把 fast 设成独立 openai 后，
probe 端点收到的是 `POST /v1/chat/completions model=fast-model shape=openai-reasoning:low`、
`max_tokens=900`、无 `thinking`；同时主对话仍打 `POST /v1/messages model=chat-model`、
`thinking={type:enabled,budget_tokens:4096}`、`output_config={effort:xhigh}`、
`temperature` 不发送（开了 thinking 就不能显式传温度）。

## 跟随形态下「预算为 0」不是没跟随，是辅助端点的 max_tokens 放不下

一次性对比 chat 与 fast 全套推理字段时出现过一处不一致：
`thinking_budget` 主 1024、辅 0。看着像跟随没生效，其实是归一化的正确行为：
`normalizeTuning` 要求预算 **≥1024 且 < 本端点的 max_tokens**，
当时辅助端点的「轻量输出上限」是 900——1024 ≥ 900，预算放不下，只能清成 0
（发一个 `budget_tokens ≥ max_tokens` 的请求会被官方直接 400）。

把辅助端点的 max_tokens 调到 4096 后，逐字段对比全部相等：

| 字段 | chat | fast（跟随） |
|---|---|---|
| protocol / base_url / model | anthropic / …modelharbor.top / deepseek-flash | 相同 |
| reasoning_effort | xhigh | xhigh |
| thinking_mode | adaptive | adaptive |
| thinking_budget | 1024 | 1024 |
| anthropic_effort | xhigh | xhigh |
| modalities | [text, image] | [text, image] |
| max_tokens / temperature | 16384 / 0.85 | 4096 / 0.3（**故意不同**） |

所以「跟随」只放过三个「辅助请求该有多轻」的值，其余一律严格相等。
界面上的提示也写清楚了：想把后台换成更便宜的小模型，把右上角切成「独立配置」。

## Anthropic 三旋钮打到真实端点：逐字段回读

不是「代码里有这个字段」就算接通。做了一次透传抓包（本地代理把请求体
关键字段 dump 后再原样转发到真实端点，凭证不落日志），三种模式各打一轮：

```
thinking_mode=enabled  budget=2048 effort=high
  {"max_tokens":16384,"model":"deepseek-flash","output_config":{"effort":"high"},
   "stream":true,"thinking":{"budget_tokens":2048,"type":"enabled"}}
thinking_mode=adaptive effort=xhigh
  {"max_tokens":32,"model":"deepseek-flash","output_config":{"effort":"xhigh"},
   "stream":true,"thinking":{"type":"adaptive"}}
thinking_mode=disabled
  {"max_tokens":32,"model":"deepseek-flash","stream":true,"thinking":{"type":"disabled"}}
```

三条对应关系：`enabled` 一定带 `budget_tokens`；`adaptive` 只给 type、不给预算
（预算交给模型自己决定），但 `output_config.effort` 照发；`disabled` 只发 disabled、
不回吐 effort。另外注意 **开了 thinking 之后 `temperature` 不再发送**——
官方硬要求，代码里是显式置 0 + `omitempty` 让出的。

同一时刻辅助端点（当时是独立 openai）打在 `/v1/chat/completions`、
`reasoning_effort=medium`、`max_tokens=4096`、无 `thinking` 字段，
证明两条链路真的各走各的协议。

## 关系图上一条线上「糊掉的文字」：不是多段文字，是十几条线横穿一个标签

用户截了张图，红框里一条线上有一团看不清的东西，问「这是多段文字吗」。

放大到 6 倍看那团像素，再上 DOM 探针一量，结论是**两件事**：

### 1. 主因：后画的线横穿了先画的标签

原来的渲染是「每条边把自己的 `<line>` 和 `<text>` 画在同一个 `<g>` 里」，
SVG 的绘制顺序就是 DOM 顺序，于是**后面的线直接划在已画好的文字上**。
实测（96 节点 / 62 边，放大到 164%）：

| 标签 | 被多少条线穿过 | 其中在它之后绘制 |
|---|---|---|
| 考虑开发 | 16 | 12 |
| 在等待交付 | 16 | 1 |
| 在考察 | 15 | 14 |
| 在考虑学习 | 15 | 12 |
| 放弃学习 | 12 | 9 |

「在考察」被 15 条线穿过、14 条压在它上面——字被切成碎片，看上去就像一团
重叠的字，但 DOM 里只有**一个** `<text>`，内容就是「在考察」。

### 2. 次因：同一对节点之间的多条关系，标签精确重合

真实数据里同一对节点常有多条关系：`用户→贾维斯` **9 条**、`用户→k8s 面板` 3 条、
`用户→kubernetes` 2 条……中点坐标完全一样，9 个词画在同一个像素位置。
这不是「显示 bug」，是数据本身的形状（同一对实体在不同时刻/不同记忆里
留下了不同的关系词），界面必须负责把它们分开。

### 修法

1. **分三层绘制**：`graph-edges`（全部线）→ 节点圆点 → `graph-labels`（全部文字）。
   文字永远最后画，任何线都不可能再压住它。
2. **文字加底色描边**：`stroke="#080c12"` + `paint-order="stroke"` +
   `stroke-linejoin="round"`（屏幕恒定 3.2px）。stroke 跟着字形轮廓走，
   不像矩形底衬那样挡住邻居。像素级对比验证有效：有描边时线在字前被切断，
   去掉描边后线直接穿过文字。
3. **同组关系沿边分散**：第 i 条画在 `(i+1)/(n+1)` 处（一条时仍放正中），
   再交替往法向偏半格。这样 `用户→贾维斯` 的 9 条关系沿边铺开，
   而不是全堆在中点。
4. **标签放置时做碰撞消解**：先试原位，撞了就往法向挪（0, ±1, ±1.5, ±2 … ±4 格），
   挪不开才不画；**把最终位置存下来给渲染层用**，避免「测的位置」和
   「画的位置」不一致导致检测白做。
5. 字号 8.5 → **9.5px**，颜色提亮（`#6b7c93` → `#8194ab`，高亮 `#cfe0f2`）。

### 一个把修复抵消掉的错误（留档）

第一次改完，同组标签间距实测还是 0~0.9px。原因有两层：

- `edgeGroups` 用 `useEffect + ref` 存，**ref 变化不触发重渲染**：首帧读到空 Map
  （`findIndex` 返回 -1 → 全不偏移），effect 跑完即使写了 ref 也不会重画。
  改成 `useMemo` 才对。
- 碰撞盒宽度乘了 `0.95`——方向反了。实测「估算宽度 / 实际渲染宽度」：
  中文 1.009、短西文 1.05、最小 0.823，也就是说估算**偏小**，
  再乘 0.95 只会让检测更迟钝。改成 `*1.12` 并把盒高从 13px 校准到
  基线上 10 / 下 4（9.5px 字号的行框实测 14px）。

### 实测结果

18 个「视口 × 缩放」组合（1500/1000/390 宽 × 0.9~4.4 倍）：

| 指标 | 修前 | 修后 |
|---|---|---|
| 文字重叠（字迹真正相压） | 每个组合 1~15 处 | **全部 0** |
| 单标签被线横穿 | 最多 26 条 | 0（文字层在最后） |
| 同组关系标签最小间距 | 0px（完全重合） | 0~0.7px 紧贴，绝大多数 ≥1.3px |
| 边标签屏幕字号 | 8.5px | 9.5px |
| 自适应 fillH | 93~98% | 95.7%（未受影响） |
| 越界节点/标签 | 0 | 0 |

截图：`after-fix.png`（复现用户截图视角）、`fixed-dense.png`、
`halo-compare.png`（有/无描边的像素对比）、`fixed-phone-1x.png`。

## 预览：150% 把内容裁掉、以及「扩展名骗人」的表格与文本

用户发了两张截图：一张是关系图（上一节），另一张是 docx 预览——上方还留着窄窄一条正文，
下面整块空白。放大到 150% 之后尤其明显。

### 根因：缩放被加在**宽度**上，内容比弹窗宽就被裁掉

旧实现给 iframe 直接设 `width: ${zoom}%`。容器是 1130px，150% 就成了 1695px，
iframe 是块级元素、容器 `overflow` 又没开，于是右边 565px 直接被切在可视区外：

| 写法 | inner 计算宽 | iframe 宽 | 超出容器 | 被裁 |
|---|---|---|---|---|
| 旧 `width:150%` | 1695px | 1695px | **565px** | 右侧 565px |
| 新 `zoom:150%` | 1130px | 1130px | 0 | 0 |

还原方式：临时加 `?oldzoom=1` 开关跑同一段测量（取证后已删除），
两组数字就是上表。

**修法**：`ZoomBox` 容器永远 100% 宽，缩放只作用在内容层，用 CSS
`zoom`（参与布局计算，放大后由外层 `overflow:auto` 出滚动条）而不是
`transform: scale()`（不改变布局尺寸，放大后仍然按 100% 排版、只是被画大，
右侧照样溢出）。表格/文本/代码/JSON/Markdown/文档/网页共用这一个容器。
验证：docx / html 在 150% 下 `frameOverflowsBody=false`、`clipped=0`，
表格列宽保持 1130px、行高按 1.5 倍增长（30.9 → 45.9px）。

### 表格与文本预览：xlsx / csv / tsv / json / md / 代码

用户点名要 xlsx、csv 这类文件能预览。新增：

| 类型 | 解析方式 | 渲染 |
|---|---|---|
| xlsx / xls / ods / xlsb | SheetJS（浏览器内存） | 表格，首行当表头，行号 + 粘性表头 |
| csv / tsv / psv / 分隔文本 | 自写 RFC4180 解析 | 同上，自动识别 `,` `\t` `;` `\|` |
| json | `JSON.parse` 后格式化 | 等宽高亮无、出错退回原文 |
| md | react-markdown + gfm | 标题/表格/代码块 |
| 代码（.go/.py/.ts…） | 按行切 | 带行号、等宽 |
| 图片/音频/视频 | 浏览器原生 | 对应标签 |

两个实现细节值得记：

- **分隔符靠「一致性」判，不靠「总出现次数」**。CSV 里逗号当然最多，但若某些行
  的备注字段里写了一串逗号（`"说好,再议,下周"`），总次数法就会选错、整张表错位。
  现在的做法是取前 20 行统计每种候选分隔符每行出现次数，取「各行次数相同且 > 0」
  的那个；引号内的分隔符不计入。
- **解析要认引号**（`"北京, 朝阳"` 是一个字段、`""` 是转义引号、字段内可含换行）。
  `split(',')` 在这类数据上必然错位，而分享出来的 CSV 里这种字段极常见。

xlsx 体积 500KB（gzip 162KB），所以 **mammoth / xlsx / react-markdown 全部改成
动态 `import()`**：首屏从 1.89MB 降到 **1.21MB（gzip 387KB）**，比加功能之前
（1.51MB）还小；xlsx 拆成独立 chunk，只在真的预览表格时才下载。

### 让模型来指定预览格式

浏览器只能按扩展名与 MIME 猜，而真实世界里这两样经常骗人：

- 财务系统导出的「报表.xls」其实是 HTML 表格；
- 数据同学给的 `数据.txt` 内容是分号分隔的 CSV；
- 采集脚本写的 `.log` 里其实是一行一条 JSON；
- `.csv` 有时候是制表符分隔。

**只有读过内容的一方才知道该怎么渲染**。所以 `share` 工具新增 `preview` 参数，
模型可以显式指定：`table / csv / tsv / json / text / code / markdown / html /
pdf / docx / image / audio / video`。前端拿到后：

1. 优先按它选渲染器（并在标题旁显示一个「由 AI 指定」标签，让用户知道这不是猜的）；
2. 留下兜底：没指定时按扩展名/MIME，再不行加载后嗅探内容
   （`text` 看起来像表格就转表格、像 JSON 就格式化）；
3. 不认识的值直接丢弃（`normalizePreview`），不让乱写的东西透到界面。

后端还收几个同义写法（`spreadsheet/excel/sheet → table`、`plain/txt/log → text`、
`source → code` …），因为模型即使看到枚举也偶尔写近义词，直接丢掉太浪费它读过的内容。

**前后端清单必须一致**：`agent.PreviewFormats` 与前端 `PREVIEW_FORMATS` 多一个少一个
都会造成「模型说 table、界面还是当文本」这种哑失败且不报错。加了
`TestSharePreviewFormatListMatchesFrontend` 读前端源码做交叉校验。

端到端验证（假模型 → 真工具 → 真落库 → 真前端）：
模型返回 `share{path:"部门表.txt", preview:"table"}` → 落库
`shares[0].preview = "table"` → 卡片图标变成表格 → 弹窗标题「表格」+「由 AI 指定」
→ 分隔符显示「分号」→ 渲染出 3 行 4 列（姓名/部门/工号）。

## 「知识实体 75 / 记忆链接 3」：建链阈值按真实模型校准，跑的却是哈希向量

做完关系图截图后核数字，发现一处明显不合理：82 条记忆、75 个知识实体、
99 条实体关系，但 `memory_links`（记忆之间的链）**只有 3 条**。
关系图看着很丰富，记忆之间却几乎不连，整张图其实是散的。

**根因**：`linkRelated` 的建链阈值硬编码 `s > 0.78`，那是按真实 embedding
模型（如 text-embedding-3-small）校准的。而没配 embedding 时走的是内置
**哈希向量**（Hashing Trick），它的相似度分布整体低一个量级——实测这个库
79 条记忆的 3081 个两两相似度：中位数 **0.069**，最大 0.939，
超过 0.78 的只有 **3 对**。所以每次写入新记忆都「找不到邻居」，几乎不建链。

顺带发现同一个数被用在两个地方，而另一处（检索的置信闸门）早就分模式了：
`floor = 0.30`（真实）/ `0.22`（哈希）。建链这里漏掉了这个处理。

**修法**：

- 阈值与「用哪种向量」绑定：哈希模式 **0.35**、真实模型 **0.55**。
  两边都比召回闸门高——召回错了只是多一条候选，建链是**永久写入**，
  宁可少连几条。
- 每条记忆保留最强邻居从 3 条放宽到 4 条：阈值 0.35 时只能捞到十几对，
  一个话题簇里靠后的那条常排不进前 3（k8s 那簇有 5 条记忆）。
- 新增 `Engine.RebuildLinks`：老记忆不会因为阈值变化自动重连，
  所以补一次历史修复。用 kv 标记幂等（`rebuild_memory_links_v2`），
  启动时调用，失败只 log 不阻止启动；**只补不删**（已有链接本身没错）。

**0.35 是实测定的，不是拍的**。逐条看这 13 对超 0.35 的记忆，全是真相关：
k8s 五条互相连（「已彻底失去兴趣」/「不想再学」/「没兴趣且别再提」…）、
搬家三条、多格式交付两条、小狗两条。放到 0.22 会捞到 115 对，
里面混着大量只是共享「用户」一词的噪声。

**结果**：`links` 3 → **18**（补建 15 条），抽样检查权重最高的几条，
配对的都是同一件事的不同说法（0.939 的搬家、0.803 的 k8s）。

**回归**：`TestLinkRelatedBuildsLinksInHashMode`（哈希模式下必须能建链，
且不能把无关的「猫」连进存储项目那一簇——退回去就 FAIL）、
`TestRebuildLinksIsIdempotent`（连调两次，第二次必须返回 0 且链接数不变）。

这件事的性质值得记一笔：它不是「功能没做完」，而是**一个参数只对一种部署
形态校准过**。同一个值在两条代码路径上都出现时，其中一条改了而另一条没改，
是最容易漏的一类 bug——因为两处单独看都「有道理」。

## 设置页截图里的 `sk-8d••••••••fea8`：掩码保留了 5 位前缀

给 README 拍设置页截图时，肉眼看 `API Key` 那一行的提示是
`当前已配置：sk-8d••••••••fea8`。当时没在意——直到把图放进仓库才意识到，
这张图会永久留在公开的 README 里。

**根因**：`maskKey` 写的是 `k[:5] + "••••••••" + k[len-4:]`。保留前 5 位是
为了让用户「认得出来是哪把 Key」，但 `sk-` / `sk-ant-` / `sk-proj-` 这类前缀
本身就带着厂商与用途信息——拼上尾部 4 位，足够让别人确认「这人在用哪家的哪种 Key」，
也让撞库/社工多一条线索。而它出现的地方恰恰是最不该留痕的：设置页截图、日志、
贴到 issue 里的 config。

**修法**：只留尾部 4 位，前面统一 8 个 `•`；长度 ≤ 4 的整串遮蔽。
尾部 4 位够用户判断「换没换」，泄漏了也复原不出凭据。

**回归**：`internal/server/routes_test.go::TestMaskKeyNeverLeaksPrefix`
——不仅断言以尾部 4 位结尾，还断言结果里**不含原 Key 的前 5 个字符**、
不含 `sk-` / `sk-ant`。这类断言必须盯着「不能出现什么」，只断言「结尾对」的测试
挡不住前缀泄漏。

**顺带**：这条 `server` 包此前没有任何测试文件，加了一个之后总数 143 → 144。

**教训**：截图也是交付物。功能代码里已经守住的边界（Key 不入日志、不入提交），
在「渲染到屏幕上再拍成 PNG」这条路径上会被绕过——因为那条路径上没人检查。
凡是要进 README 的截图，拍完应逐张核对敏感字段。

## 关系图 99 条边只画出 96 条：AddEdge 不维护端点

给记忆页重拍截图时顺手核数字：`/api/memories/graph` 返回 75 个节点、
96 条边，但库里 `edges` 明明是 99 条。差的这 3 条不是随机丢的，
全是端点不在 `entities` 表里的那种。

**根因**：`GraphData` 只渲染「两端都能在节点列表里找到」的边——
这是对的，找不到端点就画不出线。问题在上游：`AddEdge` 直接把模型抽出的
三元组写进 `edges`，**从不保证 `src`/`dst` 在 `entities` 里有行**。
模型写 `用户 → 在2026-12-12心情低落 → 情绪低落事件`，
其中「情绪低落事件」是个它现编的事件名，从没作为独立实体被提及过，
于是这条边永远画不出来。库里那 3 条就是这类：

```
用户 → 有       → 头皮瘙痒伴头皮屑问题
用户 → 偏好     → 圆滚滚的小型幼犬
用户 → 在2026-12-12心情低落 → 情绪低落事件
```

**修法**：

- `AddEdge` 写入前调 `ensureEntities(src, dst)`，端点缺失就补一行。
  用 `mentions=0`：这次它们只是关系的端点，并没有「被提及」，给 1 会让
  节点半径虚胖、也会让「提及次数」这个统计口径失真。
- 历史数据靠 `RepairEdgeEntities` 补（一条 SQL 找出 `edges` 里
  `LEFT JOIN entities` 为空的端点，`kv` 标记 `repair_edge_entities_v1` 幂等），
  `cmd/jarvis/main.go` 启动时调一次，失败只 log 不阻止启动。

**结果**：`entities` 75 → 78、`edges` 99 条全部可见（`/api/memories/graph`
从 96 → 99），关系图节点 156 个圆点、填充率 94.6%、越界 0。

**回归**：`TestAddEdgeCreatesMissingEndpoints`（边写入后端点必须在
`entities` 里、`GraphData` 必须能渲染这条边、端点 `mentions` 必须是 0）、
`TestRepairEdgeEntitiesIsIdempotent`（补一次返回 2，第二次返回 0，
补完边数不变）。

**教训**：`GraphData` 里那个 `if !names[srcID] || !names[dstID] { continue }`
是一处**静默丢弃**。它本身没错（没有端点的边没法画），但它把上游的数据
写入缺陷完全遮住了——统计数字对不上时，光看渲染层永远找不出原因。
凡是这种「过滤掉画不出来的数据」的地方，都该有一条计数或日志，
否则丢多少、丢了什么，没人知道。

## 文档里的「二进制 19.5 MB」是未剥离符号的构建物

修完关系图端点后核对 ARCHITECTURE 的产物尺寸，顺手验了一遍：
`make build` 走的是 `-ldflags "-s -w"`（剥符号 + 去 DWARF），
实测 **13.3 MB**；带符号的 `go build` 是 18.6 MB。

文档原来写 19.5 MB——那个数更接近**未剥离**的口径，可能是在
某次 `go build`（不走 Makefile）之后量的。差 6 MB 不是小数目，
尤其这段文字本身就是在讲「产物有多大」：

```
产物尺寸：二进制 19.5 MB → 13.3 MB（make build，-s -w 剥离符号；未剥离约 18.6 MB）
```

同时把「内嵌前端 2.0 MB」的构成拆细：首屏 JS 1.21MB / gzip 387KB、
按需 chunk 308KB / gzip 96KB、xlsx 500KB / gzip 162KB、CSS 47KB / gzip 11KB。
gzip 数都是 `gzip -c` 实测，不是估的。

另外这节还留着「版本控制：未 `git init`」——仓库早就 init 并提交了 7 次，
一并改掉。**文档里这类「项目当前状态」的陈述最容易腐烂**：
它写的时候是对的，之后没人回头改，读者看到就会以为是现状。

## HTML 预览点不动：「安全」写成 sandbox="" 的代价

用户报：分享一个网页（抽象笑话机），预览里按钮点不动、计数停在「第 0 个，共 0 个」。

**根因**：`sandbox=""`。空值的沙箱**关闭一切**——脚本、表单、弹窗、甚至
同源访问。于是那份 HTML 里 `<script>` 一行都没跑：`total` 没被填成 15、
`joke` 还是占位文案「按一下。」、`onclick` 不会触发。页面看起来"渲染出来了"，
实际是个死图。

这是当初为了防 XSS 做的过度收紧。正确的做法不是"要么全禁要么全放"：

| sandbox 取值 | 脚本 | 读到本站 cookie/DOM | 结论 |
|---|---|---|---|
| `""` | 禁 | 禁 | 太严，交互页全废 |
| `allow-scripts allow-same-origin` | 开 | **能** | **等于没沙箱**——同源文档可以 `frameElement` 摘掉自己的 sandbox |
| `allow-scripts`（本项目） | 开 | 禁（不透明源） | 正确 |

关键认知：**`allow-scripts` 与 `allow-same-origin` 同时给会互相抵消**。
前者让脚本能跑，后者让脚本有权限改回 `frameElement.sandbox`。只给 `allow-scripts`
时文档处于**不透明源**（opaque origin，`location.origin === 'null'`），
脚本能跑但 `document.cookie` 为空、父页面 DOM 拿不到。

**A/B 对照实测**（同一份攻击载荷：改父页面标题 + 写父页面 localStorage）：

```
无 sandbox            title改掉=true   localStorage被写=true
sandbox=allow-scripts title改掉=false  localStorage被写=false
```

对照组能攻破、实验组两处全拦住，说明沙箱真的生效，不是"看起来生效"。

**顺带一个必须修的坑**：不透明源里 `localStorage` 一碰就抛 `SecurityError`。
大量正常页面第一行就是 `localStorage.getItem('theme')`，于是整段脚本在那一行崩掉——
**表现和被禁脚本一模一样**（按钮不动、数字全 0），很容易误判成沙箱没放开。
所以注入了内存版 Storage 垫片（`injectStorageShim`），API 形状一致、只是不落盘。
实测同一页面：

```
无垫片 → 停在「未初始化」（脚本崩在 localStorage）
有垫片 → 「初始化完成 theme=dark」
```

垫片必须在页面脚本**之前**执行，所以是拼在 `<head>` 开头的独立 `<script>`，
不能用 React 层的东西（那时已经晚了一步）。

**同时放开的还有**：`allow-forms`（表单提交）、`allow-popups`（`target=_blank`）、
`allow-modals`（`alert/confirm`）、`allow-downloads`。这些都是真实交互页会用到的。
仍然**不给** `allow-top-navigation`——那个能让页面把整个主站导航走。

**给了开关**：工具栏加了「允许脚本」，默认开、可随时关。关掉时回到原来的
纯静态渲染（`sandbox=""`）。给用户一个"我信不过这个页面"的出口，
比只留一个默认值更好。

**回归证据**（1440×1000，DPR 2，同一会话 `d3f16f7c`）：
- 打开：`第 1 个，共 15 个`，笑话已渲染，`sandbox="allow-scripts allow-forms ..."`
- 真实鼠标点击 3 次（`Input.dispatchMouseEvent`，不是 JS `.click()`）：
  `第 3 个`，笑话从「熬夜研究」变成「地铁 clone」，按钮 hover 背景变化正常
- 关掉开关：`第 0 个，共 0 个` + 「按一下。」+ `sandbox=""` —— 精确复现了用户报的现象，
  反向证明根因就是这个属性

## 分享网页的 MIME 是 application/octet-stream

修完上面的点击问题，截图里卡片仍显示 `application/octet-stream`。查下去是两个
独立的扩展名→MIME 映射表（后端的 `server.guessMime` 和 agent 的 `guessMediaMime`）
都只覆盖了图片/音视频/PDF/少量文本，`.html` / `.htm` / `.css` / `.js` / `.xml` /
`.docx` / `.xlsx` / `.pptx` 全部落到兜底的 `application/octet-stream`。

后果：卡片上把这个网页显示成一个"二进制包"，用户不知道能不能点开；
前端也只能靠模型给的 `preview` 参数兜底，模型没给就退化成下载。

**修法**：两张表都补齐文本与 Office 类型。`guessMediaMime` 的注释里本来就写着
"复用模态工具的映射表"，实际上早就分叉了——这类"同一个概念两个实现"是漏改高发区。

**顺带发现的真漏洞**：`inlineSafe` 用的是
`strings.HasPrefix(mime, "image/")`，于是 **`image/svg+xml` 也被判成可以内联**。
SVG 是 XML 文档，能内嵌 `<script>` 和 `onload`——同源 inline 渲染一个上传的 SVG，
等于给攻击者一个存储型 XSS。改成**枚举白名单**并显式排除 SVG。

**历史数据**：库里已存的分享 `shares_json.mime` 还是旧值，
按 URL/标题扩展名逐条纠正（4 条，含那条 html）。

**回归**：`TestGuessMimeKnowsTextFormats`、`TestInlineSafeRejectsScriptableTypes`
（后者同时断言 `image/svg+xml`、`text/html`、`text/javascript` 必须走下载）、
`TestGuessMediaMimeCoversDocsAndWeb`。

**教训**：安全相关的默认值，写成"默认拒绝 + 枚举白名单"才不容易出事。
`HasPrefix("image/")` 这种写法看着方便，但把将来新增的每一种可执行图片格式
都默认为安全——SVG 就是第一个踩中的。

## H5 上的三处挤压：工具栏、MIME 行、「回到最新」按钮

用户在手机上（约 320~390px 宽）点了分享卡片，报了三处问题。逐条都是**窄屏下
横向空间不够**的同一个病根，但表现和修法不同。

### 1. 预览工具栏把控件挤爆（溢出 118px）

`.doc-preview-bar` 是 `display:flex` 且没设 `flex-wrap`，子元素又是默认可收缩的。
320px 宽时整条需要 369px：

```
类型标签 44 + 允许脚本 80 + 缩放控件 192 + 重载 22 + gap 4×10 + padding 28 = 369
```

后果：`.doc-kind-tag` 的「网页」被压成竖排两行（高 37px），缩放档位被裁到只剩
「15」，并且工具栏自己出现横向滚动条、把 body 撑出溢出。

**修法分两级**（按可用宽度收起次要信息，而不是硬塞）：

| 宽度 | 处理 | 实测 barOver |
|---|---|---|
| > 520px | 不变（4 档缩放 + 完整文字） | 0 |
| ≤ 520px | 隐藏「允许脚本」文字（留开关 + tooltip）、缩放只留 3 档 | 0 |
| ≤ 380px | 缩放控件整体隐藏（用双指缩放代替） | 0 |

另外给 `.doc-preview-bar > *` 加 `flex:0 0 auto; white-space:nowrap`，
从根上禁止子元素被压扁——被压扁的「网页」标签和半个按钮，比没有更糟。

实测 320 / 360 / 390 三个宽度，`barOver` 全部为 **0**，工具栏高度 54 → 37px。

### 2. 分享卡片上的 MIME 把「下载」挤到第二行

卡片 `.share-meta` 里直接渲染完整 MIME：

```
application/vnd.openxmlformats-officedocument.spreadsheetml.sheet
```

`max-width:180px` 在 334px 宽的卡片上占掉一半，配合 `.share-action{margin-left:auto}`
把「下载」挤到下一行，并且与 MIME 的右端**水平重叠**（MIME right=339 > 下载 x=331）。

**修法有两层**：

1. 结构上让 MIME 成为**唯一可压缩项**（`flex:0 1 auto; min-width:0`），
   其它项 `flex:none`；这样任何宽度下都不会重叠。
2. 语义上根本不显示完整 MIME —— 用户关心的是「这是什么」，不是 IANA 全名。
   `shortMime()` 折成 `Excel / Word / PDF / PNG / HTML`，完整值放 `title` 属性，
   悬停/长按仍可查。

实测：MIME 宽度 180 → **25px**，四项回到同一行（y 全等），重叠检测 false。

### 3. 「回到最新」按钮盖住卡片的「下载」（真点不到）

这个是**功能性**问题，不只是难看。`.scroll-bottom` 原本是 `.chat-wrap`
的子节点，用 `position:absolute` 定位在滚动区右下角——于是它随内容一起滚动，
并浮在聊天内容**上方**。滑到有分享卡片的位置时正好压住卡片右下角：

```
按钮  x=344..378, y=692..726
下载  x=331..367, y=691..706     ← 完全被覆盖，点不到
```

**修法**：把按钮移出滚动容器，放到新的 `.chat-area`（`position:relative`，
不滚动）里。现在它只遮住滚动区的空白边角，永远不会骑在可点击元素上。

实测 `coveredActions` 从 `[{t:"下载"}]` 变成 `[]`，按钮 y 从 692 移到 796
（贴在输入框正上方）。

### 顺带修掉的：模型给 .xlsx 填 preview="table" 会渲染出乱码

拍演示截图时 xlsx 预览是一屏 `PK\x03\x04...`。根因不在渲染层，在**归一化**：
`normalizePreview` 把 `xlsx/xls/ods` 折成 `table`，而 `table` 在前端的语义是
「分隔文本表格」——走 `fetch().text()` 把 ZIP 当字符读。

修法：这些是**二进制容器**，归一化成空串，让前端按扩展名走 SheetJS。
前端也加了一层 `resolveKind()`：即便模型仍填了 `table/text/code/json`，
只要文件类型是 `sheet/docx/pdf`，以文件为准（并因此不再显示「由 AI 指定」标签，
因为实际生效的不是模型的选择）。

**这轮最该记住的一点**：原来的 `TestSharePreviewHint` 里写着 `{"xlsx","table"}`，
即**测试把 bug 当成期望值固定下来了**。测试通过不代表行为正确——它只证明
「和当初写测试时的想法一致」。改完之后那条断言变成了 `{"xlsx",""}`。

## README 截图曾用真实会话：一次隐私事故

用户把仓库从公开改成私有，原因是截图里带进了个人对话内容。

**做错了什么**：为了让截图「真实」，我直接拿运行中的真实数据拍了全部 11 张图，
其中包含私人生活细节、聊天正文、以及设置页上的真实凭据尾号。

**正确的做法**：文档截图必须用**演示数据**，与用户数据物理隔离。现在：

- 独立数据目录与独立配置（端点 `api.example.com`、Key 为占位值）
- 演示实例跑在独立端口，不读生产配置文件
- 全部素材程序生成（PNG / WAV / DOCX / XLSX / HTML）
- 业务内容围绕一个虚构项目，数字真实但不指向任何真实的人

**教训**：截图也是交付物，而「真实截图」不等于「用真实数据」。
公开文档里的每个像素都会被永久保存和检索，用户数据里最敏感的往往
不是密码，而是**生活细节**。凡是要进仓库的截图，一律走演示数据。

**后续处理**：已用 `git filter-branch --tree-filter` 重写全部历史，
把每个提交里的截图对象替换成安全版，再强制推送覆盖远端。

## 窄屏网页预览被压成竖条：量错了对象

上一轮我声称修好了 H5 预览，其实没有。用户复测后指出「每行只剩两三个字」。

**我错在哪**：我只量了 **iframe 元素自身的宽度**（251px），看起来"有宽度、
没溢出"，于是判定正常。但真正要看的是 **iframe 内部渲染出来的排版效果**——
内容被压到 251px 后，一个 `max-width:640px` 的桌面卡片、22px 字号，
每行只放得下 2~3 个汉字。**尺寸正确 ≠ 观感正确**，我漏掉了后一半。

根因两层：

1. 弹窗 `min(1180px, 94vw)` 减去内边距后，320px 手机只剩 251px、
   266px 老设备只剩 200px；
2. `.doc-zoom-inner` 用 `flex:1`，跟着容器一起缩，iframe 于是永远等于容器宽。

**修法**：给内容层一个**保底宽度**，低于它就横向滚动，而不是继续压缩。

| 视口 | 内容层宽度 | 内部滚动量 |
|---|---|---|
| 266px | 300px | 100px |
| 320px | 300px | 49px |
| 390px | 317px（铺满） | 0 |
| 768px | 672px（铺满） | 0 |
| 1440px | 1130px（铺满） | 0 |

**踩到的坑**：最初写 `min-width: min(360px, 100%)`——百分比会先按父容器
（251px）解析，取 min 后还是 251px，**等于完全没写**。改成绝对值和媒体查询
之后才生效。这类"看起来更安全"的写法（用 min 防溢出）反而静默失效。

**顺带修的**：弹窗标题栏用 antd `<Space>`（不换行）加 52vw 文件名，
窄屏上「由 AI 指定」被裁掉一半。改成 flex，文件名是唯一可收缩项。

**教训**：验证 UI 修复必须看**渲染结果**，不能只看盒模型尺寸。
这次能一次修对，是因为把真实页面的截图逐张看过去——而不是只跑断言。

## 「重启了但还是老样子」：index.html 没有缓存头

用户反馈重启后界面没变。查下来服务确实在跑、产物也是新的，问题在浏览器缓存。

**根因**：`index.html` 完全没有发 `Cache-Control`。没有显式缓存头时，浏览器会
按**启发式规则**自行估算缓存时长（通常取 Last-Modified 距今的一定比例，几分钟到
几小时不等）。而 `index.html` 正是入口——它里面写着当前该加载哪个 hash 的
JS/CSS 文件名。被缓存住之后，浏览器一直拿旧 index 去引用**已经被删掉的旧 assets**，
表现就是「部署了新版本，界面还是老的」。

**修法**：按文件名区分策略。

| 资源 | Cache-Control | 理由 |
|---|---|---|
| `assets/index-CMe-jFIX.js`（带 hash） | `public, max-age=31536000, immutable` | 内容变了文件名就变，不可能拿到旧版 |
| `index.html`（不带 hash） | `no-cache, must-revalidate` | 入口文件，必须每次回源确认 |

用 `no-cache` 而不是 `no-store`：允许 304，省流量但保证正确性。

**一个实现细节的坑**：判断「有没有 hash」不能取最后一个 `-` 之后的部分——
vite 的 hash 自己就可能含 `-`（`index-CMe-jFIX` 的 hash 是 `CMe-jFIX`），
那样只剩 `jFIX` 四个字符，判定失败。正确做法是从第一个 `-` 起算整段长度。
写测试时正是这条断言先红了一次，才发现的。

**判断偏保守**：认不出 hash 就退回 `no-cache`，只损失一点缓存；
绝不能把 `index.html` 误判成可缓存。`TestHasContentHashIsConservative`
同时钉住了正例与五个反例。

**顺带修的**：标题栏的 × 压在「由 AI 指定」标签上。antd 的关闭按钮是
absolute 定位、header 的 `padding-right` 为 0，实测 320px 下标签右端 285px、
按钮从 265px 开始，重叠 20px。给 header 留 44px 右侧空间后 `overlapWithClose`
从 true 变 false。

**教训**：静态资源不发显式缓存头，等于把「用户何时能看到新版本」交给浏览器的
启发式猜测。这类问题在开发时几乎发现不了（开发者一直在刷缓存），
却会在每次部署后稳定命中用户。

## H5（iPhone Safari）网页预览被压成竖条：`zoom` 作用在 iframe 祖先上是不可靠的

用户在 iPhone Safari 上打开网页预览，内容挤在左侧十几字宽的一条里，右侧全空。
我这边用 Chrome 模拟了 266/320/390/440/481/590/768/1440 各种宽度，**全都正常**，
一度误判成「你访问的不是这个进程」。

**根因**：CSS `zoom` 作用在 iframe 的**祖先元素**上时，各家引擎对
「iframe 内部布局视口要不要跟着缩放」的处理不一致——这一点规范没有统一。
Chrome 会连同内部视口一起缩；Safari / WKWebView 只缩渲染结果，
内部仍按未缩放的父宽排版。于是出现：元素框被 CSS `min-width` 撑到了 360px，
但文档实际按 198px 排版，再被拉伸，看起来就是一根竖条。

我前两轮一直在给**父层**加 `min-width`/媒体查询，本质是在跟这个不一致性搏斗，
所以每次改完 Chrome 都正常、真机依旧。

**修法**：flow 类文档（html / docx）彻底不用 `zoom`。
缩放改为直接作用于 **iframe 自己的像素宽度**：

```
--doc-flow-w = max(360, round(容器实测宽 × zoom / 100)) px
iframe { width: var(--doc-flow-w, 360px) }
```

容器宽由 JS 的 `ResizeObserver` 实测（复用 `useElementSize`），取 `max(保底 360, 实际)`
再写成具体 px。这样就绕开了「内部视口怎么算」这个跨引擎差异：
iframe 的 width 是明确值，Safari 和 Chrome 都只能按它排版。

实测（UA 覆写成 iPhone Safari，视口 440×956@3 / 390×844@3 / 264×374@2 / 481×166@2）：

| 视口 | body | iframe | `--doc-flow-w` |
|---|---|---|---|
| 440 | 364 | 364 | 364px |
| 390 | 317 | 360 | 360px |
| 264 | 198 | 360 | 360px |
| 481 | 402 | 402 | 402px |

**教训**：CSS 属性作用在**跨文档边界**（iframe 祖先）时，不能假设各浏览器一致。
这类问题本地模拟全都绿、只有真机复现——用户报「真机和我看到的不一样」时，
第一反应应该是「我的验证手段可能压根没覆盖那个引擎」，而不是怀疑用户看错。
