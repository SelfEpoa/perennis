# 贾维斯 · 设计文档（Jarvis Design Notes）

> 一个"有记忆、有情绪、会自己思考"的数字人 Agent。
> 目标是让人感觉**在和一个持续存在的存在对话**，而不是在调用一个无状态的补全接口。

---

## 1. 设计第一性原理

一个真正"像人"的对话体，需要同时满足四件事：

| 维度 | 人的特征 | 工程对应物 |
|---|---|---|
| 连续性 | 记得昨天、记得你 | 长期记忆（episodic / semantic）+ 巩固（consolidation） |
| 内在性 | 有没说出口的念头 | 内心独白（inner monologue）+ 情绪状态机 |
| 主体性 | 会主动开口、有偏好 | 主动性调度（proactive）+ 人格漂移（personality drift） |
| 关系性 | 对熟人和陌生人不一样 | 关系模型（trust / intimacy / rapport） |

传统 Chat 接口 = `f(prompt) -> text`。贾维斯 = `f(prompt, self, memory, mood, relationship) -> (thought, text, state')`。

---

## 2. 记忆系统（Memory）

### 2.1 分层结构

参考 **Tulving (1972)** 对人类记忆的分类，以及 **MemGPT (Packer et al., 2023, arXiv:2310.08560)** 的"LLM as OS"分层思想：

```
┌──────────────────────────────────────────────┐
│ Core Memory（工作记忆 / 上下文内）             │  ← 人格、当前关系、最近 8~12 条高相关记忆
├──────────────────────────────────────────────┤
│ Recall Memory（会话历史，可检索）              │  ← 全部消息原文 + 会话摘要
├──────────────────────────────────────────────┤
│ Archival Memory（长期归档，跨会话永久）         │  ← episodic / semantic / procedural / reflection
├──────────────────────────────────────────────┤
│ Graph Memory（实体-关系图，HippoRAG 式）        │  ← 「主人 → 在做一个项目 → 贾维斯」
└──────────────────────────────────────────────┘
```

记忆类型（`kind`）：

- `episodic` 情景记忆：发生过的事（"2024-05-12 他熬夜到 3 点和我说项目上线了"）
- `semantic` 语义记忆：事实与偏好（"他喜欢黑咖啡，不加糖"）
- `procedural` 程序记忆：做事的方式（"他不喜欢长篇大论，先给结论"）
- `reflection` 反思：对自我或关系的洞察（"我发现自己在他焦虑时应该更简短"）
- `identity` 身份：贾维斯自我叙事的一部分
- `goal` 目标/待办：他提过要做的事

### 2.2 写入（Encoding）

每个回合生成记忆的时机有两处：

1. **回合中**：思考阶段（pre-think）与工具调用 `remember(...)` 会把明确的事实立刻写入。
2. **巩固期**：每 N 个回合或会话空闲时，异步跑一次 *consolidation*：把会话中的碎片提炼成 `semantic` / `reflection`，并衰减无用记忆。

写入时计算 `importance ∈ [0,1]`（由模型自评 + 启发式规则：含时间/人名/偏好/情绪词加权）。

### 2.3 检索（Retrieval）

三个信号融合，参考 **Generative Agents (Park et al., UIST 2023, arXiv:2304.03442)** 的 retrieval score 与 **Cormack et al. (2009)** 的 RRF：

```
recency    = exp(-ln2 · Δt_hours / half_life_hours)      # 指数遗忘
strength   = 1 - exp(-access_count / 3)                   # 复述强化 (MemoryBank)
importance = 模型评分
relevance  = RRF(BM25_rank, Vector_rank)                  # 混合检索
score      = 0.30·relevance + 0.25·importance + 0.25·recency + 0.20·strength
```

- **BM25 (Robertson & Zaragoza, 2009)**：中文按「字 + 二元组」切分，拉丁文按词切分，`k1=1.2, b=0.75`。
- **向量**：优先调用配置的 embedding 接口；没有则退化到**本地确定性 hash-embedding**（char n-gram 哈希投影 + L2 归一化），保证零依赖可用。
- **RRF**：`Σ 1/(60 + rank_i)`，两路结果融合，避免任何一路的分数尺度问题。

### 2.4 遗忘与巩固（Forgetting & Consolidation）

参考 **MemoryBank (Zhong et al., AAAI 2024, arXiv:2305.10250)** 的艾宾浩斯遗忘曲线，与 **互补学习系统理论 (McClelland et al., 1995)** —— 海马体快速编码情景、皮层缓慢抽取语义：

```
retention(t) = exp(-Δt_days / S),   S = 0.5 + 1.2·access_count + 2.0·importance + 1.5·pinned
```

- `retention < 0.12` 且未置顶 → 归档（不删除，可被图检索找回）。
- 高 `importance` 或 `pinned` 的记忆几乎不衰减。
- 每轮巩固会生成"教训"型记忆（Reflexion, Shinn et al., 2023, arXiv:2303.11366）。

### 2.5 图记忆（Graph Memory）

参考 **HippoRAG (Gutiérrez et al., NeurIPS 2024, arXiv:2405.14831)** 与 **Zep/Graphiti (arXiv:2501.13956)**：

- 记忆写入时抽取实体（规则 + 模型，二者取并集）与关系三元组。
- 检索时除了直接命中，还做**一跳扩散**（spreading activation）：命中实体的邻居记忆加权加入候选。
- 这让"他"和"主人的妹妹"之间的间接关联也能被召回。

### 2.6 记忆的自我编辑

参考 **A-MEM (Xu et al., 2025, arXiv:2502.12110)** 的 Zettelkasten 思路：新记忆写入时与已有记忆建立链接（后续可人力或模型合并/淘汰），并在 `memory_links` 中保存。UI 中可查看、编辑、删除任意记忆——用户对 AI 的记忆拥有最终解释权。

---

## 3. 思维系统（Thinking）

### 3.1 双层认知循环

参考 **Kahneman《思考，快与慢》** 的 System 1 / System 2：

```
输入 ──► ① 评估（System 1，快，小模型，JSON）
          ├─ 情绪评估 (OCC appraisal → PAD 坐标)
          ├─ 重要性判断
          ├─ 记忆写入草稿
          └─ 内心独白（第一人称，不发给用户）
       ──► ② 检索（记忆 + 关系 + 时间上下文）
       ──► ③ 推理（System 2，主流模型，可带工具，流式输出）
       ──► ④ 反思（异步，写入 reflection / 更新人格与关系）
```

①③④ 的所有阶段都会通过 WebSocket 事件推送到前端，用户可以看到贾维斯"在心里想什么"——这是产品最有魅力的一层。

### 3.2 情绪模型（Affect）

- **PAD 三维模型 (Mehrabian)**：`valence`(愉悦) / `arousal`(唤醒) / `dominance`(掌控)。
- **OCC 认知评价理论 (Ortony, Clore, Collins, 1988)**：情绪由「事件 → 目标 → 评价」产生，因此评估器输出的是"这件事对他意味着什么"，而不是贴标签。
- 情绪是**状态量**：每轮向人格基线回归 `mood = mood·e^{-λΔt} + baseline·(1-e^{-λΔt})`，避免情绪被上一轮永久绑架。
- 情绪影响**表达**：高唤醒 → 句子更短、感叹更多；低愉悦 → 更克制、更少玩笑。

### 3.3 人格（Personality）

- **大五人格 (Big Five / OCEAN, Costa & McCrae)**：开放性、尽责性、外向性、宜人性、神经质，取值 `[0,1]`。
- **CAPS 认知-情感人格系统 (Mischel & Shoda, 1995)**：人格不是固定标签，而是"如果…就…"的情境行为模式，因此 prompt 中除了特质还包含 `if-then` 行为签名。
- **缓慢漂移**：每次反思根据交互体验微调特质（幅度 ≤ 0.01），长期使用后贾维斯会"越长越像"这段关系塑造出的样子。UI 可查看人格演化曲线。

### 3.4 关系模型（Relationship）

四个维度，`[0,1]`，带自然衰减与事件强化：

- `trust` 信任：被坦诚对待 / 保守秘密
- `intimacy` 亲密：分享私事、情绪暴露
- `respect` 尊重：专业能力被认可
- `familiarity` 熟悉：交互次数与时长

称呼、语气、主动性阈值都由关系向量决定：`intimacy < 0.3` 时不会主动开玩笑，`trust > 0.7` 时才会主动提醒"你昨天说的那件事"。

---

## 4. 主动性（Proactivity）

参考 **Generative Agents** 的 plan/reflect 循环与 **Reflexion** 的自我驱动：

- 调度器每分钟检查：空闲时长、待办/提醒到期、上次主动开口距今、当日配额。
- 触发条件满足 → 生成一句"轻量开场"（不刷屏、不重复、可被忽略）。
- 所有主动消息都会记录在案，避免"黏人"。

---

## 5. 工程结构

```
cmd/jarvis            入口
internal/config       YAML + ENV 配置
internal/llm          OpenAI / Anthropic 双协议适配（流式 + 工具调用）
internal/store        SQLite（modernc.org/sqlite，纯 Go，零 CGO）
internal/memory       编码 / 混合检索 / 遗忘 / 巩固 / 图扩散
internal/mind         人格 / 情绪 / 关系状态机
internal/agent        认知循环 / 提示词 / 工具 / 反思 / 主动调度
internal/server       HTTP API + WebSocket + 内嵌前端
web                   Vite + React + antd 前端
```

## 6. 数据流

```
浏览器 ──ws──► server ──► agent.Turn
                            │
                            ├─► mind.Appraise (LLM JSON)  ──► thought 事件
                            ├─► memory.Retrieve            ──► recall 事件
                            ├─► llm.Stream (tools loop)    ──► token / tool 事件
                            └─► memory.Remember + state'   ──► done 事件
```

`done` 事件携带本回合的 `thought`（内心独白全文）与 `tools`（工具调用轨迹），
与落库内容完全一致，因此刚生成的消息无需刷新就能展开看到推理过程；
刷新后从 `messages.thought` / `messages.tools_json` 读回同样的内容。

## 7. 参考文献

1. Park, J. S., et al. *Generative Agents: Interactive Simulacra of Human Behavior.* UIST 2023. arXiv:2304.03442
2. Packer, C., et al. *MemGPT: Towards LLMs as Operating Systems.* arXiv:2310.08560
3. Zhong, W., et al. *MemoryBank: Enhancing Large Language Models with Long-Term Memory.* AAAI 2024. arXiv:2305.10250
4. Xu, W., et al. *A-MEM: Agentic Memory for LLM Agents.* arXiv:2502.12110, 2025
5. Gutiérrez, B. J., et al. *HippoRAG: Neurobiologically Inspired Long-Term Memory for LLMs.* NeurIPS 2024. arXiv:2405.14831
6. Shinn, N., et al. *Reflexion: Language Agents with Verbal Reinforcement Learning.* NeurIPS 2023. arXiv:2303.11366
7. Cormack, G. V., Clarke, C. L. A., Buettcher, S. *Reciprocal Rank Fusion outperforms Condorcet and individual Rank Learning Methods.* SIGIR 2009.
8. Robertson, S., Zaragoza, H. *The Probabilistic Relevance Framework: BM25 and Beyond.* 2009.
9. Mehrabian, A. *Basic Dimensions for a General Psychological Theory.* 1980.（PAD 模型）
10. Ortony, A., Clore, G. L., Collins, A. *The Cognitive Structure of Emotions.* 1988.（OCC 评价理论）
11. Costa, P. T., McCrae, R. R. *NEO PI-R Professional Manual.* 1992.（大五人格）
12. Mischel, W., Shoda, Y. *A Cognitive-Affective System Theory of Personality.* Psychological Review, 1995.
13. McClelland, J. L., McNaughton, B. L., O'Reilly, R. C. *Why there are complementary learning systems in the hippocampus and neocortex.* Psychological Review, 1995.
14. Tulving, E. *Episodic and semantic memory.* 1972.
15. Kahneman, D. *Thinking, Fast and Slow.* 2011.
16. Chhikara, P., et al. *Mem0: Building Production-Ready AI Agents with Scalable Long-Term Memory.* arXiv:2504.19413, 2025.
