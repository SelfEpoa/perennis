import { useEffect, useLayoutEffect, useMemo, useRef, useState } from 'react'
import type { Attachment, ChatMessage, ToolEvent, Appraisal, TraceItem } from '../types'
import { STAGE_LABEL, fmtTime } from '../utils'
import { api } from '../api'
import { message, Tooltip } from 'antd'
import { MessageAttachments, PendingChip } from './AttachmentView'
import ShareCards from './ShareCards'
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
  PaperClipOutlined,
  FileImageOutlined,
  AudioOutlined,
  VideoCameraOutlined,
  FileOutlined,
  MessageOutlined,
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
  onSend: (text: string, attachments?: Attachment[]) => void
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
  // 待发送附件：只存元数据，文件本体已经由 /api/uploads 落盘。
  const [atts, setAtts] = useState<Attachment[]>([])
  const [uploading, setUploading] = useState(0)
  const fileRef = useRef<HTMLInputElement>(null)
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
    if ((!t && atts.length === 0) || thinking || uploading > 0) return
    onSend(t, atts)
    setInput('')
    setAtts([])
  }

  function onKeyDown(e: React.KeyboardEvent<HTMLTextAreaElement>) {
    if (e.key === 'Enter' && !e.shiftKey && !e.nativeEvent.isComposing) {
      e.preventDefault()
      submit()
    }
  }

  /** 把一批文件上传成元数据。只上传、不读内容，返回的都是 name/mime/size/path。 */
  async function addFiles(files: File[]) {
    if (files.length === 0) return
    const room = Math.max(0, 16 - atts.length)
    const picked = files.slice(0, room)
    if (files.length > room) {
      message.warning(`一次最多附 16 个文件，已忽略多余的 ${files.length - room} 个`)
    }
    setUploading((n) => n + picked.length)
    for (const f of picked) {
      try {
        const meta = await api.upload(f, f.name)
        setAtts((prev) => [...prev, meta])
      } catch (e) {
        message.error(`${f.name} 上传失败：${String(e)}`)
      } finally {
        setUploading((n) => n - 1)
      }
    }
  }

  function onPaste(e: React.ClipboardEvent<HTMLTextAreaElement>) {
    // 截图粘贴（浏览器会给 image/png 的 File）与直接粘贴文件都走这里。
    const items = e.clipboardData?.items
    if (!items) return
    const files: File[] = []
    for (const it of items) {
      if (it.kind !== 'file') continue
      const f = it.getAsFile()
      if (f) {
        // 截图没有文件名，给个能看出是粘贴件的时间戳名字。
        const named = f.name && f.name !== 'image.png'
          ? f
          : new File([f], `粘贴-${new Date().toISOString().slice(0, 19).replace(/[:T]/g, '-')}.${extOf(f.type)}`, { type: f.type })
        files.push(named)
      }
    }
    if (files.length > 0) {
      e.preventDefault()
      void addFiles(files)
    }
  }

  const isEmpty = messages.length === 0
  const streaming = live.thinking || !!live.draft

  return (
    <div className="chat-area">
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
      </div>

      {/* 「回到最新」放在滚动容器**外面**。
          以前它是 .chat-wrap 的子节点（absolute 定位于滚动区右下角），
          结果题目浮在聊天内容上方：滑到有分享卡片的位置时，正好盖住
          卡片右下角的「下载」链接（平行屏幕上实测按钮 y=692、
          下载 y=691，完全重叠，点不到）。
          放到外面之后它只遮住滚动区的空白边角，永远不会骑在可点击元素上。 */}
      {showJump && (
        <button className="scroll-bottom" onClick={jumpToBottom} title="回到最新">
          <ArrowDownOutlined />
        </button>
      )}

      <div className="composer">
        {(atts.length > 0 || uploading > 0) && (
          <div className="attach-strip">
            {atts.map((a, i) => (
              <PendingChip
                key={a.url || a.path || a.name + i}
                a={a}
                onRemove={() => setAtts((prev) => prev.filter((_, j) => j !== i))}
              />
            ))}
            {uploading > 0 && (
              <div className="attach-chip attach-loading">
                <LoadingOutlined /> <span>上传中 {uploading}</span>
              </div>
            )}
          </div>
        )}
        <div className="composer-inner">
          <input
            ref={fileRef}
            type="file"
            multiple
            hidden
            onChange={(e) => {
              const fs = Array.from(e.target.files || [])
              e.target.value = ''
              void addFiles(fs)
            }}
          />
          <Tooltip title="上传文件（只发元数据，内容由我按自己的能力去读）">
            <button
              className="attach-btn"
              onClick={() => fileRef.current?.click()}
              disabled={thinking || atts.length >= 16}
              aria-label="上传文件"
            >
              <PaperClipOutlined />
            </button>
          </Tooltip>
          <textarea
            ref={taRef}
            value={input}
            onChange={(e) => setInput(e.target.value)}
            onKeyDown={onKeyDown}
            onPaste={onPaste}
            placeholder={thinking ? `${name} 还在回应…` : `给 ${name} 发消息，可粘贴图片`}
            rows={1}
            enterKeyHint="send"
            disabled={thinking && !input}
          />
          <button
            className="send-btn"
            onClick={submit}
            disabled={(!input.trim() && atts.length === 0) || thinking || uploading > 0}
            aria-label="发送"
            title="Enter 发送"
          >
            ↑
          </button>
        </div>
        <div className="composer-hint">
          <span>Enter 发送 · Shift+Enter 换行 · 可直接粘贴图片</span>
          <span>附件只发元数据，{name} 按自己支持的模态去读取</span>
        </div>
      </div>
    </div>
  )
}

/* ---------------- 空状态 ---------------- */

/** 从 MIME 推一个扩展名，用于给粘贴的截图命名。 */
function extOf(mime: string): string {
  const m = (mime || '').toLowerCase()
  if (m.includes('png')) return 'png'
  if (m.includes('jpeg') || m.includes('jpg')) return 'jpg'
  if (m.includes('webp')) return 'webp'
  if (m.includes('gif')) return 'gif'
  if (m.includes('wav')) return 'wav'
  if (m.includes('mpeg') || m.includes('mp3')) return 'mp3'
  if (m.includes('mp4')) return 'mp4'
  if (m.includes('webm')) return 'webm'
  return 'bin'
}

function EmptyState({ onPick, hasKey }: { onPick: (t: string) => void; hasKey: boolean }) {  return (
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
        {(m.attachments?.length ?? 0) > 0 && <MessageAttachments items={m.attachments!} />}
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
        {(m.shares?.length ?? 0) > 0 && <ShareCards items={m.shares!} />}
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
