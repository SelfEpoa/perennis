import { useEffect, useMemo, useRef, useState } from 'react'
import { App as AntApp, Tooltip, Button, Spin } from 'antd'
import {
  MessageOutlined,
  BulbOutlined,
  DatabaseOutlined,
  SettingOutlined,
  PlusOutlined,
  MenuOutlined,
  DeleteOutlined,
  ThunderboltOutlined,
  MenuFoldOutlined,
  MenuUnfoldOutlined,
} from '@ant-design/icons'
import { api, connectWS } from './api'
import type {
  AgentEvent,
  Appraisal,
  Attachment,
  ChatMessage,
  ConfigView,
  MemoryStats,
  MindView,
  Session,
  ToolEvent,
} from './types'
import ChatView from './components/ChatView'
import MindViewPanel from './components/MindPanel'
import MemoryPanel from './components/MemoryPanel'
import SettingsPanel from './components/SettingsPanel'
import { ErrorBoundary } from './components/ErrorBoundary'
import { relTime } from './utils'

type Tab = 'chat' | 'mind' | 'memory' | 'settings'

const TABS: Tab[] = ['chat', 'mind', 'memory', 'settings']

/** 从 URL hash 读初始面板，刷新/分享链接后能回到同一页。 */
function tabFromHash(): Tab {
  const h = (window.location.hash || '').replace(/^#\/?/, '')
  return (TABS as string[]).includes(h) ? (h as Tab) : 'chat'
}

interface LiveState {
  thinking: boolean
  thoughts: { stage: string; text: string }[]
  recalled: { id: string; content: string; kind: string }[]
  tools: ToolEvent[]
  draft: string
  appraisal: Appraisal | null
}

const emptyLive = (): LiveState => ({
  thinking: false,
  thoughts: [],
  recalled: [],
  tools: [],
  draft: '',
  appraisal: null,
})

export default function App() {
  const { message } = AntApp.useApp()

  const [tab, setTab] = useState<Tab>(tabFromHash)
  const [sessions, setSessions] = useState<Session[]>([])
  const [current, setCurrent] = useState<string>('')
  const [messages, setMessages] = useState<ChatMessage[]>([])
  const [live, setLive] = useState<LiveState>(emptyLive)
  const [wsStatus, setWsStatus] = useState<'open' | 'closed' | 'connecting'>('connecting')
  const [mind, setMind] = useState<MindView | null>(null)
  const [stats, setStats] = useState<MemoryStats | null>(null)
  const [config, setConfig] = useState<ConfigView | null>(null)
  const [booting, setBooting] = useState(true)
  const [sidebarOpen, setSidebarOpen] = useState(false)
  // 桌面端可把侧栏收成图标条，选择记在本地
  const [collapsed, setCollapsed] = useState(() => {
    try {
      return localStorage.getItem('jarvis.sidebar') === 'collapsed'
    } catch {
      return false
    }
  })

  useEffect(() => {
    try {
      localStorage.setItem('jarvis.sidebar', collapsed ? 'collapsed' : 'expanded')
    } catch {
      /* 隐私模式下忽略 */
    }
  }, [collapsed])

  // 面板与 URL hash 双向同步
  useEffect(() => {
    const onHash = () => setTab(tabFromHash())
    window.addEventListener('hashchange', onHash)
    return () => window.removeEventListener('hashchange', onHash)
  }, [])

  useEffect(() => {
    if (tabFromHash() !== tab) window.location.hash = tab === 'chat' ? '' : tab
    if (tab === 'memory' || tab === 'mind') refreshAux()
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [tab])

  // 事件回调要用到最新状态，用 ref 避免闭包过期
  const currentRef = useRef(current)
  currentRef.current = current

  // ---------- 初始化 ----------
  useEffect(() => {
    ;(async () => {
      try {
        const [list, cfg] = await Promise.all([api.listSessions(), api.getConfig()])
        setConfig(cfg)
        if (list.length > 0) {
          setSessions(list)
          await openSession(list[0].id)
        } else {
          const s = await api.createSession('初次见面')
          setSessions([s])
          setCurrent(s.id)
        }
        refreshAux()
      } catch (e) {
        message.error(String(e))
      } finally {
        setBooting(false)
      }
    })()
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [])

  async function openSession(id: string) {
    setCurrent(id)
    currentRef.current = id
    setLive(emptyLive())
    try {
      const { messages } = await api.getSession(id)
      setMessages(messages || [])
    } catch (e) {
      message.error(String(e))
      return
    }
    // 这个会话可能还在跑（刷新 / 切走又切回）。服务端保留了一份进行中快照，
    // 拿回来就能把思考过程、已生成的正文、工具轨迹一次性接上，
    // 否则界面会显示成空闲——这正是「后端还在处理，前端却不动了」的根因。
    await restoreLive(id)
  }

  /** 从服务端拉一次进行中快照并还原到界面。 */
  async function restoreLive(id: string) {
    try {
      const snap = await api.getLive(id)
      if (!snap?.running || currentRef.current !== id) return
      setLive({
        thinking: true,
        thoughts: snap.thoughts || [],
        recalled: (snap.recalled || []).map((m) => ({ id: m.id, content: m.content, kind: m.kind })),
        tools: snap.tools || [],
        draft: snap.draft || '',
        appraisal: null,
      })
    } catch {
      /* 快照拉不到不算错，界面按空闲处理 */
    }
  }

  async function refreshAux() {
    try {
      const [m, s] = await Promise.all([api.getMind(), api.memoryStats()])
      setMind(m)
      setStats(s)
    } catch {
      /* 忽略 */
    }
  }

  // ---------- WebSocket ----------
  useEffect(() => {
    const stop = connectWS(handleEvent, (st) => {
      setWsStatus(st)
      // 断线期间发生的事都丢了。重连成功后补一次快照，
      // 这样「页面开着但网断了」回来也能看到还在跑的这一轮。
      if (st === 'open' && currentRef.current) void restoreLive(currentRef.current)
    })
    return stop
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [])

  function handleEvent(ev: AgentEvent) {
    // 事件带了会话归属。不是当前会话的直接丢弃——否则切到别的会话后，
    // 后台那一轮的 token/tool/done 会渲染到眼前这个会话里。
    if (ev.session && currentRef.current && ev.session !== currentRef.current) {
      // done / error 需要清理全局状态（后台那轮确实结束了），但不碰消息列表。
      if (ev.type === 'done' || ev.type === 'error') {
        api.listSessions().then(setSessions).catch(() => {})
      }
      return
    }
    switch (ev.type) {
      case 'user': {
        const { id, content, seq, proactive, attachments } = ev.data
        setMessages((prev) => {
          if (prev.some((m) => m.id === id)) return prev
          // 避免与发送时的乐观渲染重复：若存在同内容且 id 以 tmp- 开头的占位消息，
          // 就把它替换成服务端确认的真实消息，而不是再插一条。
          const tmpIdx = prev.findIndex(
            (m) => m.id.startsWith('tmp-') && m.content === content,
          )
          const real = {
            id,
            session_id: ev.session || currentRef.current,
            role: proactive ? 'system' : 'user',
            content,
            thought: '',
            created_at: ev.at / 1000,
            seq,
            tokens_in: 0,
            tokens_out: 0,
            proactive,
            attachments: attachments ?? [],
          } as ChatMessage
          if (tmpIdx >= 0) {
            const next = [...prev]
            next[tmpIdx] = real
            return next
          }
          return [...prev, real]
        })
        setLive({ ...emptyLive(), thinking: !proactive })
        break
      }
      case 'think':
        // done 之后 postTurn 还会继续播报内心活动（记忆编码、巩固）。
        // 那些不属于这一轮对话，收进来会让界面重新变成「思考中」并多出一条空轮次。
        setLive((l) =>
          l.thinking || l.draft ? { ...l, thoughts: [...l.thoughts, ev.data] } : l,
        )
        break
      case 'appraisal':
        setLive((l) => ({ ...l, appraisal: ev.data }))
        break
      case 'state':
        setMind((m) => (m ? { ...m, state: ev.data.state } : m))
        break
      case 'recall':
        if (ev.data.memory) {
          const mem = ev.data.memory
          setLive((l) =>
            l.thinking || l.draft
              ? {
                  ...l,
                  recalled: [...l.recalled, { id: mem.id, content: mem.content, kind: mem.kind }],
                }
              : l,
          )
        }
        break
      case 'token':
        setLive((l) => ({ ...l, draft: l.draft + ev.data.text }))
        break
      case 'reasoning':
        setLive((l) =>
          l.thinking || l.draft
            ? { ...l, thoughts: [...l.thoughts, { stage: 'reasoning', text: ev.data.text }] }
            : l,
        )
        break
      case 'tool':
        setLive((l) => {
          if (!l.thinking && !l.draft) return l
          const idx = l.tools.findIndex((t) => t.id === ev.data.id)
          if (idx >= 0) {
            const next = [...l.tools]
            next[idx] = { ...next[idx], ...ev.data }
            return { ...l, tools: next }
          }
          return { ...l, tools: [...l.tools, ev.data] }
        })
        break
      case 'done': {
        const final = ev.data
        setMessages((prev) => {
          if (prev.some((m) => m.id === final.message_id)) return prev
          return [
            ...prev,
            {
              id: final.message_id,
              session_id: currentRef.current,
              role: 'assistant',
              content: final.content,
              // 带上本回合的内心独白与工具轨迹，刚生成的消息也能展开看推理过程
              thought: final.thought || '',
              tools: final.tools || [],
              shares: final.shares || [],
              created_at: Date.now() / 1000,
              seq: prev.length + 1,
              tokens_in: final.usage?.prompt_tokens || 0,
              tokens_out: final.usage?.completion_tokens || 0,
              proactive: !!final.proactive,
            } as ChatMessage,
          ]
        })
        setLive(emptyLive())
        refreshAux()
        api.listSessions().then(setSessions).catch(() => {})
        break
      }
      case 'error':
        setLive(emptyLive())
        message.error(ev.data.error)
        break
      case 'proactive_start':
        break
    }
  }

  // ---------- 发送 ----------
  async function send(text: string, attachments: Attachment[] = []) {
    const t = text.trim()
    if (!t && attachments.length === 0) return
    if (!config?.has_key) {
      message.warning('还没有配置模型 API Key，请先在「设置」里填写')
      setTab('settings')
      return
    }
    if (live.thinking) return

    let sid = current
    if (!sid) {
      const s = await api.createSession((t || attachments[0]?.name || '新对话').slice(0, 20))
      setSessions((prev) => [s, ...prev])
      sid = s.id
      setCurrent(sid)
    }
    // 乐观渲染
    const tmpId = `tmp-${Date.now()}`
    setMessages((prev) => [
      ...prev,
      {
        id: tmpId,
        session_id: sid,
        role: 'user',
        content: t,
        thought: '',
        created_at: Date.now() / 1000,
        seq: prev.length + 1,
        tokens_in: 0,
        tokens_out: 0,
        proactive: false,
        attachments,
      },
    ])
    setLive({ ...emptyLive(), thinking: true })
    try {
      await api.chat(sid, t, attachments)
    } catch (e) {
      setLive(emptyLive())
      setMessages((prev) => prev.filter((m) => m.id !== tmpId))
      message.error(String(e))
    }
  }

  async function newSession() {
    try {
      const s = await api.createSession('新的对话')
      setSessions((prev) => [s, ...prev])
      setCurrent(s.id)
      setMessages([])
      setLive(emptyLive())
      setTab('chat')
      setSidebarOpen(false)
    } catch (e) {
      message.error(String(e))
    }
  }

  async function removeSession(id: string, e: React.MouseEvent) {
    e.stopPropagation()
    try {
      await api.deleteSession(id)
      const next = sessions.filter((s) => s.id !== id)
      setSessions(next)
      if (current === id) {
        if (next.length > 0) await openSession(next[0].id)
        else await newSession()
      }
    } catch (err) {
      message.error(String(err))
    }
  }

  const navItems: { key: Tab; icon: React.ReactNode; label: string }[] = [
    { key: 'chat', icon: <MessageOutlined />, label: '对话' },
    { key: 'mind', icon: <BulbOutlined />, label: '内在' },
    { key: 'memory', icon: <DatabaseOutlined />, label: '记忆' },
    { key: 'settings', icon: <SettingOutlined />, label: '设置' },
  ]

  const currentSession = useMemo(
    () => sessions.find((s) => s.id === current),
    [sessions, current],
  )

  const tier = mind?.tier || '—'
  const moodLabel = mind?.mood || '—'

  if (booting) {
    return (
      <div
        style={{
          height: '100%',
          display: 'flex',
          alignItems: 'center',
          justifyContent: 'center',
          flexDirection: 'column',
          gap: 18,
        }}
      >
        <div className="core">
          <div className="core-ring" />
          <div className="core-ring" />
          <div className="core-ring" />
          <div className="core-center thinking" />
        </div>
        <Spin />
      </div>
    )
  }

  return (
    <div className={`app ${collapsed ? 'collapsed' : ''}`}>
      {sidebarOpen && <div className="mobile-mask" onClick={() => setSidebarOpen(false)} />}      <aside className={`sidebar ${sidebarOpen ? 'open' : ''}`}>
        <div className="brand">
          <div className="brand-orb" />
          <div className="brand-text">
            <div className="brand-name">{config?.name || '贾维斯'}</div>
            <div className="brand-sub">persistent agent</div>
          </div>
        </div>

        <div className="sidebar-nav">
          {navItems.map((n) => (
            <Tooltip key={n.key} title={collapsed ? n.label : ''} placement="right">
              <button
                className={`nav-btn ${tab === n.key ? 'active' : ''}`}
                onClick={() => {
                  setTab(n.key)
                  if (n.key !== 'chat') setSidebarOpen(false)
                  if (n.key === 'memory' || n.key === 'mind') refreshAux()
                }}
                aria-label={n.label}
              >
                {n.icon}
                <span className="nav-label">{n.label}</span>
              </button>
            </Tooltip>
          ))}
        </div>

        <div className="sidebar-scroll">
          <div className="sidebar-section">
            <span className="sidebar-section-label">会话</span>
            <Tooltip title="新对话">
              <Button
                type="text"
                size="small"
                icon={<PlusOutlined />}
                onClick={newSession}
                style={{ color: 'var(--text-2)' }}
              />
            </Tooltip>
          </div>
          {sessions.map((s) => (
            <div
              key={s.id}
              className={`session-item ${current === s.id ? 'active' : ''}`}
              onClick={() => {
                openSession(s.id)
                setTab('chat')
                setSidebarOpen(false)
              }}
              title={s.title || '未命名'}
            >
              <div className="session-avatar">{(s.title || '未')[0]}</div>
              <div className="session-text">
                <div className="session-title">{s.title || '未命名'}</div>
                <div className="session-meta">
                  <span>{s.message_count} 条</span>
                  <span style={{ display: 'flex', alignItems: 'center', gap: 4 }}>
                    {relTime(s.updated_at)}
                    <DeleteOutlined
                      onClick={(e) => removeSession(s.id, e)}
                      style={{ fontSize: 10, opacity: 0.5 }}
                    />
                  </span>
                </div>
              </div>
            </div>
          ))}
        </div>

        <div className="sidebar-foot">
          <div
            className="foot-status"
            title={wsStatus === 'open' ? '已连接' : wsStatus === 'connecting' ? '连接中' : '已断开'}
          >
            <span className={`dot ${wsStatus === 'open' ? 'on' : 'off'}`} />
          </div>
          <div className="stat-line foot-detail">
            <span>
              <span className={`dot ${wsStatus === 'open' ? 'on' : 'off'}`} />
              {wsStatus === 'open' ? '已连接' : wsStatus === 'connecting' ? '连接中' : '已断开'}
            </span>
            <span>{tier}</span>
          </div>
          <div className="stat-line foot-detail">
            <span>记忆</span>
            <span>{stats ? `${stats.total} 条` : '—'}</span>
          </div>
          <div className="stat-line foot-detail">
            <span>情绪</span>
            <span>{moodLabel}</span>
          </div>
          {config?.has_key === false && (
            <div
              style={{
                marginTop: 6,
                padding: '6px 9px',
                borderRadius: 7,
                background: 'rgba(255,180,84,.1)',
                border: '1px solid rgba(255,180,84,.28)',
                color: '#ffc98a',
                fontSize: 11,
                lineHeight: 1.5,
              }}
            >
              未配置 API Key
            </div>
          )}
        </div>
      </aside>

      <main className="main">
        <div className="topbar">
          <Button
            type="text"
            size="small"
            icon={<MenuOutlined />}
            className="mobile-only"
            onClick={() => setSidebarOpen(true)}
            style={{ color: 'var(--text-2)' }}
          />
          <Button
            type="text"
            size="small"
            icon={collapsed ? <MenuUnfoldOutlined /> : <MenuFoldOutlined />}
            className="desktop-only"
            onClick={() => setCollapsed((v) => !v)}
            title={collapsed ? '展开侧栏' : '收起侧栏'}
            style={{ color: 'var(--text-3)' }}
          />
          <div className="topbar-title">
            {tab === 'chat'
              ? currentSession?.title || '对话'
              : tab === 'mind'
                ? '内在世界'
                : tab === 'memory'
                  ? '长期记忆'
                  : '设置'}
          </div>
          <div className="topbar-spacer" />
          {tab === 'chat' && (
            <>
              <Tooltip title="手动触发一次主动开口（调试用）">
                <Button
                  type="text"
                  size="small"
                  icon={<ThunderboltOutlined />}
                  onClick={async () => {
                    await api.triggerProactive()
                    message.info('已请求主动开口，稍等片刻')
                  }}
                  style={{ color: 'var(--text-2)' }}
                />
              </Tooltip>
              <span className="topbar-pills">
                <span className="mood-pill">{moodLabel}</span>
                <span className="tier-pill">{tier}</span>
              </span>
            </>
          )}
        </div>

        {tab === 'chat' && (
          <ErrorBoundary label="对话渲染出错">
            <ChatView
              messages={messages}
              live={live}
              name={config?.name || '贾维斯'}
              thinking={live.thinking}
              onSend={send}
              hasKey={!!config?.has_key}
            />
          </ErrorBoundary>
        )}
        {tab === 'mind' && (
          <ErrorBoundary label="内在世界渲染出错">
            <MindViewPanel view={mind} onRefresh={refreshAux} name={config?.name || '贾维斯'} />
          </ErrorBoundary>
        )}
        {tab === 'memory' && (
          <ErrorBoundary label="记忆面板渲染出错">
            <MemoryPanel stats={stats} onStatsChange={refreshAux} />
          </ErrorBoundary>
        )}
        {tab === 'settings' && (
          <ErrorBoundary label="设置渲染出错">
            <SettingsPanel
              config={config}
              onSaved={async () => {
                const c = await api.getConfig()
                setConfig(c)
                refreshAux()
              }}
            />
          </ErrorBoundary>
        )}
      </main>
    </div>
  )
}
