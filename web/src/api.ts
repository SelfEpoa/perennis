import type {
  Appraisal,
  ChatMessage,
  ConfigView,
  GraphData,
  Memory,
  MemoryStats,
  DecayPoint,
  MindSnapshot,
  MindView,
  Session,
  AgentEvent,
} from './types'

async function req<T>(path: string, init?: RequestInit): Promise<T> {
  const res = await fetch(path, {
    headers: { 'Content-Type': 'application/json' },
    ...init,
  })
  const text = await res.text()
  let body: any = null
  try {
    body = text ? JSON.parse(text) : null
  } catch {
    body = text
  }
  if (!res.ok) {
    throw new Error(body?.error || `请求失败 (${res.status})`)
  }
  return body as T
}

export const api = {
  // 配置
  getConfig: () => req<ConfigView>('/api/config'),
  putConfig: (patch: Record<string, unknown>) =>
    req<{ ok: boolean }>('/api/config', { method: 'PUT', body: JSON.stringify(patch) }),
  testConfig: () =>
    req<{ ok: boolean; error?: string; reply?: string; model?: string; elapsed?: string }>(
      '/api/config/test',
      { method: 'POST' },
    ),

  // 会话
  listSessions: () => req<Session[]>('/api/sessions'),
  createSession: (title: string) =>
    req<Session>('/api/sessions', { method: 'POST', body: JSON.stringify({ title }) }),
  getSession: (id: string) =>
    req<{ session: Session; messages: ChatMessage[] }>(`/api/sessions/${id}`),
  renameSession: (id: string, title: string) =>
    req<{ ok: boolean }>(`/api/sessions/${id}`, { method: 'PATCH', body: JSON.stringify({ title }) }),
  deleteSession: (id: string) =>
    req<{ ok: boolean }>(`/api/sessions/${id}`, { method: 'DELETE' }),

  // 聊天（异步受理，结果走 WS）
  chat: (sessionId: string, message: string) =>
    req<{ ok: boolean; session_id: string }>('/api/chat', {
      method: 'POST',
      body: JSON.stringify({ session_id: sessionId, message }),
    }),

  // 内在世界
  getMind: () => req<MindView>('/api/mind'),
  putMind: (state: unknown) => req<{ ok: boolean }>('/api/mind', { method: 'PUT', body: JSON.stringify(state) }),
  getMindHistory: () => req<MindSnapshot[]>('/api/mind/history'),

  // 记忆
  listMemories: (params: { kind?: string; archived?: boolean; limit?: number; offset?: number } = {}) => {
    const q = new URLSearchParams()
    if (params.kind) q.set('kind', params.kind)
    if (params.archived) q.set('archived', '1')
    if (params.limit) q.set('limit', String(params.limit))
    if (params.offset) q.set('offset', String(params.offset))
    return req<{ items: Memory[]; total: number }>(`/api/memories?${q}`)
  },
  searchMemories: (q: string, k = 12) =>
    req<Memory[]>(`/api/memories/search?q=${encodeURIComponent(q)}&k=${k}`),
  createMemory: (body: { kind: string; content: string; importance?: number; pinned?: boolean }) =>
    req<Memory>('/api/memories', { method: 'POST', body: JSON.stringify(body) }),
  updateMemory: (id: string, body: Record<string, unknown>) =>
    req<Memory>(`/api/memories/${id}`, { method: 'PATCH', body: JSON.stringify(body) }),
  deleteMemory: (id: string) => req<{ ok: boolean }>(`/api/memories/${id}`, { method: 'DELETE' }),
  memoryStats: () => req<MemoryStats>('/api/memories/stats'),
  memoryDecay: async () => {
    const r = await req<{ points: DecayPoint[] | null; will_archive: number }>('/api/memories/decay')
    // 后端历史版本/异常情况下可能返回 null，宁可当作空数组，
    // 不能让一个 null 把整棵 React 树搞黑屏。
    return { points: r?.points ?? [], will_archive: r?.will_archive ?? 0 }
  },
  memoryGraph: async () => {
    const g = await req<GraphData>('/api/memories/graph')
    return { nodes: g?.nodes ?? [], edges: g?.edges ?? [] }
  },
  consolidate: () =>
    req<{ reflections?: { content: string; importance: number }[]; summary?: string }>(
      '/api/memories/consolidate',
      { method: 'POST' },
    ),
  exportMemories: () => req<unknown[]>('/api/memories/export'),
  importMemories: (items: unknown[]) =>
    req<{ imported: number }>('/api/memories/import', { method: 'POST', body: JSON.stringify(items) }),

  // 主动
  triggerProactive: () => req<{ ok: boolean }>('/api/proactive/trigger', { method: 'POST' }),
}

// ---------- WebSocket ----------

export function connectWS(
  onEvent: (ev: AgentEvent) => void,
  onStatus: (status: 'open' | 'closed' | 'connecting') => void,
): () => void {
  let ws: WebSocket | null = null
  let retry = 0
  let timer: number | undefined
  let closed = false

  const open = () => {
    if (closed) return
    onStatus('connecting')
    const proto = location.protocol === 'https:' ? 'wss' : 'ws'
    ws = new WebSocket(`${proto}://${location.host}/ws`)

    ws.onopen = () => {
      retry = 0
      onStatus('open')
    }
    ws.onmessage = (e) => {
      try {
        const ev = JSON.parse(e.data) as AgentEvent
        onEvent(ev)
      } catch {
        /* ignore malformed */
      }
    }
    ws.onclose = () => {
      onStatus('closed')
      if (closed) return
      retry = Math.min(retry + 1, 6)
      const delay = Math.min(1000 * 2 ** retry, 15000)
      timer = window.setTimeout(open, delay)
    }
    ws.onerror = () => {
      ws?.close()
    }
  }

  open()

  return () => {
    closed = true
    if (timer) window.clearTimeout(timer)
    ws?.close()
  }
}

export type { Appraisal }
