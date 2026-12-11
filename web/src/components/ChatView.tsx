import { useEffect, useLayoutEffect, useMemo, useRef, useState } from 'react'
import type { ChatMessage, ToolEvent, Appraisal, TraceItem } from '../types'
import { STAGE_LABEL, fmtTime } from '../utils'
import {
  LoadingOutlined,
  ArrowDownOutlined,
  DownOutlined,
  RightOutlined,
  CopyOutlined,
  CheckOutlined,
  BulbOutlined,
  ToolOutlined,
  ThunderboltFilled,
} from '@ant-design/icons'
import { Markdown } from './Markdown'

interface LiveState {
  thinking: boolean
  thoughts: { stage: string; text: string }[]
  recalled: { id: string; content: string; kind: string }[]
  tools: ToolEvent[]
  draft: string
  appraisal: Appraisal | null
}

interface Props {
  messages: ChatMessage[]
  live: LiveState
  name: string
  thinking: boolean
  hasKey: boolean
  onSend: (text: string) => void
}

const SUGGESTS = [
  '我刚搬到一个新城市，有点不适应',
  '帮我理一下这周该先做哪件事',
  '你还记得我上次说的那个项目吗',
  '今天有点累，不太想说话',
]

/** 一行内心独白：后端把它存成 "[stage] 文本"，模型原生推理则是不带前缀的纯文本。 */
interface TraceStep {
  stage: string
  text: string
}

function parseThought(raw: string): TraceStep[] {
  if (!raw) return []
  const out: TraceStep[] = []
  for (const line of raw.split('\n')) {
    const s = line.trim()
    if (!s) continue
    const m = s.match(/^\[([a-z_-]+)\]\s*(.*)$/i)
    if (m) {
      out.push({ stage: m[1].toLowerCase(), text: m[2] })
      continue
    }
    // 不以 [stage] 开头的行是同一条记录的续行——
    // 模型原生推理本来就会自己分段，落库时是一整条带换行的文本。
    // 逐行拆成新条目会变成一排重复的「推理」标签，所以并回上一条。
    const last = out[out.length - 1]
    if (last) {
      last.text += '\n' + s
    } else {
      out.push({ stage: 'reasoning', text: s })
    }
  }
  return out
}

export default function ChatView({ messages, live, name, thinking, hasKey, onSend }: Props) {
  const [input, setInput] = useState('')
  const [showJump, setShowJump] = useState(false)
  const scrollRef = useRef<HTMLDivElement>(null)
  const taRef = useRef<HTMLTextAreaElement>(null)
  const stickBottom = useRef(true)

  // 自动滚动：只有用户本来就在底部时才跟随，避免打断向上翻阅
  useLayoutEffect(() => {
    const el = scrollRef.current
    if (!el || !stickBottom.current) return
    el.scrollTop = el.scrollHeight
  }, [messages, live.draft, live.thoughts, live.tools])

  useEffect(() => {
    const el = scrollRef.current
    if (!el) return
    const onScroll = () => {
      const gap = el.scrollHeight - el.scrollTop - el.clientHeight
      stickBottom.current = gap < 120
      setShowJump(gap > 260)
    }
    el.addEventListener('scroll', onScroll, { passive: true })
    return () => el.removeEventListener('scroll', onScroll)
  }, [])

  // 视口变化（旋转屏幕、软键盘弹出、侧栏折叠）后重新贴底
  useEffect(() => {
    const onResize = () => {
      const el = scrollRef.current
      if (el && stickBottom.current) el.scrollTop = el.scrollHeight
    }
    window.addEventListener('resize', onResize)
    const vv = window.visualViewport
    vv?.addEventListener('resize', onResize)
    return () => {
      window.removeEventListener('resize', onResize)
      vv?.removeEventListener('resize', onResize)
    }
  }, [])

  // 文本框高度自适应：上限跟着视口走，横屏时不会占满屏
  useEffect(() => {
    const ta = taRef.current
    if (!ta) return
    ta.style.height = 'auto'
    const max = Math.min(window.innerHeight * 0.32, 180)
    ta.style.height = Math.min(ta.scrollHeight, Math.max(48, max)) + 'px'
  }, [input])

  function jumpToBottom() {
    const el = scrollRef.current
    if (!el) return
    stickBottom.current = true
    el.scrollTo({ top: el.scrollHeight, behavior: 'smooth' })
  }

  function submit() {
    const t = input.trim()
    if (!t || thinking) return
    onSend(t)
    setInput('')
  }

  function onKeyDown(e: React.KeyboardEvent<HTMLTextAreaElement>) {
    if (e.key === 'Enter' && !e.shiftKey && !e.nativeEvent.isComposing) {
      e.preventDefault()
      submit()
    }
  }

  const isEmpty = messages.length === 0
  const streaming = live.thinking || !!live.draft

  return (
    <>
      <div className="chat-wrap" ref={scrollRef}>
        {isEmpty && !streaming ? (
          <EmptyState onPick={(t) => onSend(t)} hasKey={hasKey} />
        ) : (
          <div className="chat-inner">
            {messages.map((m, i) => (
              <MessageRow key={m.id || i} m={m} name={name} />
            ))}

            {streaming && (
              <StreamingTurn live={live} name={name} thinking={thinking} />
            )}
            <div style={{ height: 8 }} />
          </div>
        )}
        {showJump && (
          <button className="scroll-bottom" onClick={jumpToBottom} title="回到最新">
            <ArrowDownOutlined />
          </button>
        )}
      </div>

      <div className="composer">
        <div className="composer-inner">
          <textarea
            ref={taRef}
            value={input}
            onChange={(e) => setInput(e.target.value)}
            onKeyDown={onKeyDown}
            placeholder={thinking ? `${name} 还在回应…` : `给 ${name} 发消息`}
            rows={1}
            enterKeyHint="send"
            disabled={thinking && !input}
          />
          <button
            className="send-btn"
            onClick={submit}
            disabled={!input.trim() || thinking}
            aria-label="发送"
            title="Enter 发送"
          >
            ↑
          </button>
        </div>
        <div className="composer-hint">
          <span>Enter 发送 · Shift+Enter 换行</span>
          <span>{name} 会记住你说过的每一件重要的事</span>
        </div>
      </div>
    </>
  )
}

/* ---------------- 空状态 ---------------- */

function EmptyState({ onPick, hasKey }: { onPick: (t: string) => void; hasKey: boolean }) {
  return (
    <div className="empty-state">
      <div className="core">
        <div className="core-ring" />
        <div className="core-ring" />
        <div className="core-ring" />
        <div className="core-center" />
      </div>
      <div>
        <div className="empty-title">{hasKey ? '我在听。' : '还没接上我的大脑'}</div>
        <div className="empty-sub" style={{ marginTop: 10 }}>
          {hasKey
            ? '我不只是这次对话里的我——我记得你之前说过的项目、口味、和那些没说完的话。'
            : '先去「设置」里填一个模型地址和 API Key，我就能开始和你说话了。'}
        </div>
      </div>
      {hasKey && (
        <div className="suggests">
          {SUGGESTS.map((s) => (
            <button key={s} className="suggest" onClick={() => onPick(s)}>
              {s}
            </button>
          ))}
        </div>
      )}
    </div>
  )
}

/* ---------------- 一条历史消息 ---------------- */

function MessageRow({ m, name }: { m: ChatMessage; name: string }) {
  if (m.role === 'user') {
    return (
      <div className="turn turn-user">
        <div className="bubble-user">{m.content}</div>
        <div className="meta-user">{fmtTime(m.created_at)}</div>
      </div>
    )
  }

  // role=system 是「主动开口」的契机标记，不是一句真的对话。
  // 渲染成极小的分隔提示，否则会和它下面那句真正想说的话重复。
  if (m.role === 'system') {
    const hint = m.content.replace(/^（触发：/, '').replace(/）$/, '')
    return (
      <div className="turn-system">
        <ThunderboltFilled />
        <span>主动开口 · {hint}</span>
      </div>
    )
  }

  const steps = parseThought(m.thought)
  // 历史消息：内心独白 + 当时调用过的工具一起放进推理块
  const traceItems: TraceItem[] = [
    ...steps.map((s) => ({ kind: 'think' as const, ...s })),
    ...(m.tools || []).map((t) => ({ kind: 'tool' as const, tool: t })),
  ]

  return (
    <div className="turn turn-ai">
      <div className="avatar-ai">{name.slice(0, 1)}</div>
      <div className="ai-col">
        <div className="ai-head">
          <span className="ai-name">{name}</span>
          {m.proactive && (
            <span className="tag-proactive">
              <ThunderboltFilled /> 主动开口
            </span>
          )}
          <span className="ai-time">{fmtTime(m.created_at)}</span>
          {m.tokens_out > 0 && (
            <span className="ai-usage hide-sm">
              {m.tokens_in}↑ {m.tokens_out}↓
            </span>
          )}
        </div>

        {traceItems.length > 0 && (
          <TracePanel items={traceItems} live={false} name={name} />
        )}

        <AssistantBody text={m.content} />
      </div>
    </div>
  )
}

/* ---------------- 正在生成的一轮 ---------------- */

function StreamingTurn({
  live,
  name,
  thinking,
}: {
  live: LiveState
  name: string
  thinking: boolean
}) {
  // 内心活动与工具调用按「工具先于后续思考」的实际发生顺序交错展示：
  // 后端先发 tool(start)，再发 think("调用 …")，这里只做稳定合并。
  // 原生推理是字符/句子级增量，必须并成同一块，否则会变成一排「推理」。
  const items = useMemo(() => {
    const thinkItems: TraceItem[] = []
    for (const t of live.thoughts) {
      const last = thinkItems[thinkItems.length - 1]
      if (t.stage === 'reasoning' && last && last.kind === 'think' && last.stage === 'reasoning') {
        last.text += t.text
      } else {
        thinkItems.push({ kind: 'think' as const, ...t })
      }
    }
    const tools = live.tools.map((t) => ({ kind: 'tool' as const, tool: t }))
    return [...thinkItems, ...tools]
  }, [live.thoughts, live.tools])

  return (
    <div className="turn turn-ai">
      <div className="avatar-ai">{name.slice(0, 1)}</div>
      <div className="ai-col">
        <div className="ai-head">
          <span className="ai-name">{name}</span>
          {thinking && (
            <span className="ai-thinking">
              <LoadingOutlined /> 思考中
            </span>
          )}
        </div>

        {live.recalled.length > 0 && (
          <div className="recall-chips">
            <span className="recall-label">
              <BulbOutlined /> 想起
            </span>
            {live.recalled.slice(0, 6).map((r) => (
              <span key={r.id} className="recall-chip" title={r.content}>
                {r.content.slice(0, 40)}
                {r.content.length > 40 ? '…' : ''}
              </span>
            ))}
          </div>
        )}

        {items.length > 0 && <TracePanel items={items} live name={name} />}

        {live.draft ? (
          <AssistantBody text={live.draft} streaming />
        ) : (
          thinking && (
            <div className="skeleton-lines" aria-label="正在生成">
              <span />
              <span />
              <span />
            </div>
          )
        )}
      </div>
    </div>
  )
}

/* ---------------- 助手正文 ---------------- */

function AssistantBody({ text, streaming }: { text: string; streaming?: boolean }) {
  const [copied, setCopied] = useState(false)
  return (
    <div className="ai-body">
      <Markdown text={text} />
      {streaming && <span className="cursor-blink" />}
      {!streaming && (
        <div className="ai-actions">
          <button
            className="mini-btn"
            title="复制这条回复"
            onClick={() => {
              navigator.clipboard?.writeText(text).then(
                () => {
                  setCopied(true)
                  setTimeout(() => setCopied(false), 1400)
                },
                () => {},
              )
            }}
          >
            {copied ? <CheckOutlined /> : <CopyOutlined />}
            {copied ? '已复制' : '复制'}
          </button>
        </div>
      )}
    </div>
  )
}

/* ---------------- 推理过程 / 工具调用 ---------------- */

function TracePanel({
  items,
  live,
  name,
}: {
  items: TraceItem[]
  live: boolean
  name: string
}) {
  // 生成过程中默认展开，让用户看得见它在想什么；历史消息默认收起，不喧宾夺主。
  const [open, setOpen] = useState(live)
  useEffect(() => {
    setOpen(live)
  }, [live])

  const toolCount = items.filter((i) => i.kind === 'tool').length
  if (items.length === 0) return null

  return (
    <div className={`trace ${open ? 'open' : ''} ${live ? 'live' : ''}`}>
      <button className="trace-head" onClick={() => setOpen((v) => !v)} aria-expanded={open}>
        <span className="trace-icon">{open ? <DownOutlined /> : <RightOutlined />}</span>
        <span className="trace-title">
          {live ? '思考过程' : '推理过程'}
          <span className="trace-count">{items.length} 步</span>
          {toolCount > 0 && (
            <span className="trace-count tool">
              <ToolOutlined /> {toolCount} 次工具
            </span>
          )}
        </span>
        {live && <LoadingOutlined className="trace-spin" />}
      </button>
      {open && (
        <div className="trace-body">
          {items.map((it, i) =>
            it.kind === 'think' ? (
              <div className="trace-step" key={`t${i}`}>
                <span className={`stage-dot stage-${it.stage}`} />
                <span className={`stage-label stage-${it.stage}`}>
                  {STAGE_LABEL[it.stage] || it.stage}
                </span>
                <span className="trace-text">{it.text}</span>
              </div>
            ) : (
              <ToolCard key={`k${it.tool.id || i}`} tool={it.tool} />
            ),
          )}
          {!live && <div className="trace-foot">这些是 {name} 当时想到的，未必都写进了回复。</div>}
        </div>
      )}
    </div>
  )
}

const TOOL_LABEL: Record<string, string> = {
  recall: '检索记忆',
  remember: '写入记忆',
  forget: '遗忘记忆',
  now: '查当前时间',
  calculate: '计算',
  fetch: '抓取网页',
  memory_stats: '记忆统计',
}

function ToolCard({ tool }: { tool: ToolEvent }) {
  const [open, setOpen] = useState(false)
  const status = tool.error ? '失败' : tool.done ? '完成' : '运行中'
  const label = TOOL_LABEL[tool.name] || tool.name
  const hasDetail = !!(tool.args || tool.result || tool.error)

  return (
    <div className={`tool-card ${tool.error ? 'err' : tool.done ? 'ok' : 'run'}`}>
      <button
        className="tool-head"
        onClick={() => hasDetail && setOpen((v) => !v)}
        aria-expanded={open}
      >
        <span className="tool-chevron">
          {hasDetail ? open ? <DownOutlined /> : <RightOutlined /> : null}
        </span>
        <span className="tool-name">
          <ToolOutlined /> {label}
        </span>
        <code className="tool-raw">{tool.name}</code>
        <span className={`tool-status ${tool.error ? 'err' : tool.done ? 'ok' : 'run'}`}>
          {!tool.done && !tool.error && <LoadingOutlined />}
          {status}
        </span>
      </button>
      {open && (
        <div className="tool-detail">
          {tool.args && (
            <div className="tool-field">
              <span className="tool-field-label">参数</span>
              <pre>{prettyJSON(tool.args)}</pre>
            </div>
          )}
          {tool.result && (
            <div className="tool-field">
              <span className="tool-field-label">返回</span>
              <pre>{tool.result}</pre>
            </div>
          )}
          {tool.error && (
            <div className="tool-field error">
              <span className="tool-field-label">错误</span>
              <pre>{tool.error}</pre>
            </div>
          )}
          {!hasDetail && <div className="tool-field empty">暂无输出</div>}
        </div>
      )}
    </div>
  )
}

function prettyJSON(s: string): string {
  try {
    return JSON.stringify(JSON.parse(s), null, 2)
  } catch {
    return s
  }
}
