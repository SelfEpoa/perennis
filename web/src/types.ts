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
  embedding_enabled: boolean
  embedding_model: string
  data_dir: string
  name: string
  persona: string
  proactive_enabled: boolean
  proactive_idle_minutes: number
}

// WebSocket 事件
export type AgentEvent =
  | { type: 'user'; at: number; data: { id: string; content: string; seq: number; proactive: boolean } }
  | { type: 'think'; at: number; data: { stage: string; text: string } }
  | { type: 'appraisal'; at: number; data: Appraisal }
  | { type: 'state'; at: number; data: { state: MindState } }
  | { type: 'recall'; at: number; data: { memory: Memory | null } }
  | { type: 'token'; at: number; data: { text: string } }
  | { type: 'reasoning'; at: number; data: { text: string } }
  | { type: 'tool'; at: number; data: ToolEvent }
  | { type: 'done'; at: number; data: { message_id: string; content: string; thought?: string; tools?: ToolEvent[] | null; proactive?: boolean; usage: { prompt_tokens: number; completion_tokens: number } } }
  | { type: 'proactive_start'; at: number; data: { hint: string } }
  | { type: 'error'; at: number; data: { error: string } }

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
