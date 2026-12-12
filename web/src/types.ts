// 与 Go 后端共享的类型定义

export type MemoryKind =
  | 'episodic'
  | 'semantic'
  | 'procedural'
  | 'reflection'
  | 'identity'
  | 'goal'

export interface Memory {
  id: string
  kind: MemoryKind
  content: string
  summary: string
  importance: number
  emotional: number
  access_count: number
  pinned: boolean
  archived: boolean
  source: string
  session_id: string
  subject: string
  entities: string[] | null
  created_at: number
  updated_at: number
  last_access: number
  score?: number
  components?: Record<string, number>
}

export interface BigFive {
  openness: number
  conscientiousness: number
  extraversion: number
  agreeableness: number
  neuroticism: number
}

export interface PAD {
  valence: number
  arousal: number
  dominance: number
}

export interface Relationship {
  trust: number
  intimacy: number
  respect: number
  familiarity: number
}

export interface MindState {
  persona: BigFive
  mood: PAD
  relationship: Relationship
  turns: number
  updated: number
}

export interface MindView {
  state: MindState
  tier: string
  mood: string
  tone: string
  name: string
  persona: string
  baseline: PAD
}

export interface Session {
  id: string
  title: string
  created_at: number
  updated_at: number
  message_count: number
  summary: string
}

export interface ChatMessage {
  id: string
  session_id: string
  role: 'user' | 'assistant' | 'system'
  content: string
  thought: string
  /** 本回合的工具调用轨迹，后端持久化成 JSON 列；旧数据可能没有。 */
  tools?: ToolEvent[] | null
  mood?: unknown
  created_at: number
  seq: number
  tokens_in: number
  tokens_out: number
  proactive: boolean
  recalled?: string[]
  /** 用户消息附带文件的元数据（不含内容）。*/
  attachments?: Attachment[] | null
  /** 贾维斯主动分享给用户的资源。*/
  shares?: Share[] | null
}

/**
 * 贾维斯主动分享给用户的资源。
 *
 * 和 Attachment 正好反方向：Attachment 是用户给它的，Share 是它给用户的。
 * 两者都只带 url 之类的描述，前端直接拿 url 渲染预览或下载。
 */
export interface Share {
  /** image / audio / video / link / file */
  kind: string
  title: string
  /** 为什么想到把这个给你（它自己写的一句话）*/
  note?: string
  /** 浏览器可直接访问的地址；外链就是原 URL，本地文件走 /api/uploads/… */
  url: string
  mime?: string
  size?: number
  /** 外链时的站点名，用于卡片角标 */
  site?: string
  /**
   * 由模型指定的预览格式（table / csv / tsv / json / text / code /
   * markdown / html / pdf / docx / image / audio / video）。
   *
   * 浏览器只能按扩展名与 MIME 猜，而这两样经常骗人：导出的报表叫 .xls
   * 实际是 HTML 表格、CSV 用 .txt 存、.log 里是 JSON。读过内容的一方
   * （模型）给一个提示，预览成功率就高得多。留空时按扩展名/MIME 兜底。
   */
  preview?: string
}

/** 附件元数据：只描述、不承载内容。文件本体已经在 /api/uploads 落盘。*/
export interface Attachment {
  name: string
  mime: string
  size: number
  /** 粗分类：image / audio / video / file */
  kind: string
  /** 服务端绝对路径；未落盘时为空 */
  path?: string
  /** 浏览器可直接访问的地址（/api/uploads/…），预览与下载都用它 */
  url?: string
}

export interface Appraisal {
  emotion_delta: PAD
  salience: number
  self_disclosure: number
  emotional_depth: number
  appreciation: number
  conflict: number
  engaged: boolean
  interpretation: string
  intents: string[] | null
  should_remember: boolean
  persona_drift: Record<string, number>
}

export interface MindSnapshot {
  day: string
  at: number
  state: MindState
}

export interface MemoryStats {
  total: number
  archived: number
  by_kind: Record<string, number>
  avg_importance: number
  entities: number
  edges: number
  links: number
}

export interface DecayPoint {
  id: string
  content: string
  kind: string
  retention: number
  importance: number
  access_count: number
}

export interface GraphData {
  nodes: { id: string; label: string; kind: string; mentions: number; is_self: boolean }[]
  edges: { source: string; target: string; label: string; weight: number }[]
}

export interface ConfigView {
  protocol: string
  base_url: string
  model: string
  temperature: number
  max_tokens: number
  has_key: boolean
  key_hint: string
  fast_model: string
  /** 辅助模型是否跟随主对话（true 时下面的 fast_* 字段不生效） */
  fast_follow_chat: boolean
  fast_protocol: string
  fast_base_url: string
  fast_has_key: boolean
  fast_key_hint: string
  fast_temperature: number
  fast_max_tokens: number
  /** 辅助端点实际生效的模型与地址（跟随模式下等于 chat 的值） */
  fast_active_model: string
  fast_active_url: string
  /** 辅助端点的推理旋钮与模态：与主模型完全独立，因为它很可能是另一个模型 */
  fast_reasoning_effort: string
  fast_thinking_mode: string
  fast_thinking_budget: number
  fast_anthropic_effort: string
  fast_modalities: string[]
  embedding_enabled: boolean
  embedding_model: string
  data_dir: string
  name: string
  persona: string
  proactive_enabled: boolean
  proactive_idle_minutes: number
  /** 推理强度：'' | minimal | low | medium | high | xhigh | max */
  reasoning_effort: string
  /** Anthropic thinking.type 显式模式：'' | enabled | adaptive | between_tools | disabled */
  thinking_mode: string
  /** Anthropic thinking.budget_tokens 显式值，0 = 按强度推导 */
  thinking_budget: number
  /** Anthropic output_config.effort 显式值：'' | low | medium | high | xhigh | max */
  anthropic_effort: string
  /** 失败重试次数（不含首次，不设上限） */
  max_retries: number
  /** 两次重试之间的间隔，毫秒 */
  retry_interval_ms: number
  /** 单轮对话允许的工具调用轮数上限 */
  max_rounds: number
  /** 模型支持的输入模态，text 恒在 */
  modalities: string[]
  enable_bash: boolean
  /** 实际会使用的 shell id（配置的不可用时已回退） */
  tool_shell_effective?: string
  /** 配置的 shell 不可用、已经回退到别的了 */
  tool_shell_fallback?: boolean
  tool_shell: string
  shells: ShellOption[]
  /** 推理强度可选项（后端与两家协议对齐后的全集，兼容旧版）*/
  reasoning_levels?: { value: string; label: string }[]
  /** 按协议分组的推理控件能力：前端据此决定显示哪些项 */
  reasoning_by_protocol?: Record<string, ReasoningGroup>
  /** Anthropic thinking.type 可选项 */
  thinking_modes?: { value: string; label: string }[]
  /** Anthropic output_config.effort 可选项 */
  efforts?: { value: string; label: string }[]
}

/** 供应商返回的一个模型。 */
export interface ModelInfo {
  id: string
  display_name?: string
  created?: number
}

/** GET /api/models 的结果。 */
export interface ModelListResult {
  protocol: string
  base_url: string
  /** 真正命中的列表地址，用于排错 */
  endpoint: string
  models: ModelInfo[]
  error?: string
}

/** 一个协议下可用的推理控件。 */
export interface ReasoningGroup {
  levels: { value: string; label: string }[]
  supports_thinking_mode: boolean
  supports_effort: boolean
  default_base_url: string
}

export interface ShellOption {
  id: string
  label: string
  dialect: string
  available: boolean
  is_default: boolean
  path?: string
}

/** 正在进行的那一轮的实时快照（服务端内存里的一份拷贝）。 */
export interface LiveSnapshot {
  session_id: string
  running: boolean
  started_at: number
  thoughts: { stage: string; text: string }[]
  recalled: Memory[]
  tools: ToolEvent[]
  draft: string
}

// WebSocket 事件
export type AgentEvent =
  | { type: 'user'; at: number; session?: string; data: { id: string; content: string; seq: number; proactive: boolean; attachments?: Attachment[] | null } }
  | { type: 'think'; at: number; session?: string; data: { stage: string; text: string } }
  | { type: 'appraisal'; at: number; session?: string; data: Appraisal }
  | { type: 'state'; at: number; session?: string; data: { state: MindState } }
  | { type: 'recall'; at: number; session?: string; data: { memory: Memory | null } }
  | { type: 'token'; at: number; session?: string; data: { text: string } }
  | { type: 'reasoning'; at: number; session?: string; data: { text: string } }
  | { type: 'tool'; at: number; session?: string; data: ToolEvent }
  | { type: 'done'; at: number; session?: string; data: { message_id: string; content: string; thought?: string; tools?: ToolEvent[] | null; shares?: Share[] | null; proactive?: boolean; usage: { prompt_tokens: number; completion_tokens: number } } }
  | { type: 'proactive_start'; at: number; session?: string; data: { hint: string } }
  | { type: 'error'; at: number; session?: string; data: { error: string } }

export interface ToolEvent {
  id: string
  name: string
  args: string
  result?: string
  error?: string
  done: boolean
}

/** 一回合内的执行轨迹：内心活动与工具调用按发生顺序排在一起。 */
export type TraceItem =
  | { kind: 'think'; stage: string; text: string }
  | { kind: 'tool'; tool: ToolEvent }
