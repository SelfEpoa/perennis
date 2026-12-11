import { useEffect, useRef, useState } from 'react'
import {
  Button,
  Empty,
  Input,
  Modal,
  Form,
  Slider,
  Switch,
  Tabs,
  Tag,
  Tooltip,
  Popconfirm,
  message,
  Select,
  Spin,
} from 'antd'
import {
  SearchOutlined,
  PlusOutlined,
  DeleteOutlined,
  PushpinOutlined,
  PushpinFilled,
  ReloadOutlined,
  ExportOutlined,
  ImportOutlined,
  BulbOutlined,
} from '@ant-design/icons'
import { api } from '../api'
import type { DecayPoint, GraphData, Memory, MemoryStats } from '../types'
import { KIND_LABEL, pct, fmtTime } from '../utils'
import { useElementSize } from '../useSize'

interface Props {
  stats: MemoryStats | null
  onStatsChange: () => void
}

const KINDS = ['episodic', 'semantic', 'procedural', 'reflection', 'identity', 'goal']

export default function MemoryPanel({ stats, onStatsChange }: Props) {
  const [tab, setTab] = useState('all')
  const [items, setItems] = useState<Memory[]>([])
  const [total, setTotal] = useState(0)
  const [loading, setLoading] = useState(false)
  const [query, setQuery] = useState('')
  const [searching, setSearching] = useState(false)
  const [searchResults, setSearchResults] = useState<Memory[] | null>(null)
  const [showArchived, setShowArchived] = useState(false)
  const [addOpen, setAddOpen] = useState(false)
  const [decay, setDecay] = useState<{ points: DecayPoint[]; will_archive: number } | null>(null)
  const [graph, setGraph] = useState<GraphData | null>(null)
  const [consolidating, setConsolidating] = useState(false)
  const importRef = useRef<HTMLInputElement>(null)

  useEffect(() => {
    load()
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [tab, showArchived])

  async function load() {
    setLoading(true)
    try {
      const kind = KINDS.includes(tab) ? tab : undefined
      const res = await api.listMemories({ kind, archived: showArchived, limit: 200 })
      setItems(res.items || [])
      setTotal(res.total || 0)
      setSearchResults(null)
    } catch (e) {
      message.error(String(e))
    } finally {
      setLoading(false)
    }
  }

  async function search() {
    const q = query.trim()
    if (!q) {
      setSearchResults(null)
      return
    }
    setSearching(true)
    try {
      const res = await api.searchMemories(q, 20)
      setSearchResults(res || [])
    } catch (e) {
      message.error(String(e))
    } finally {
      setSearching(false)
    }
  }

  async function togglePin(m: Memory) {
    await api.updateMemory(m.id, { pinned: !m.pinned })
    load()
  }

  async function remove(m: Memory) {
    await api.deleteMemory(m.id)
    message.success('已删除')
    load()
    onStatsChange()
  }

  async function archive(m: Memory) {
    await api.updateMemory(m.id, { archived: true })
    load()
    onStatsChange()
  }

  async function doConsolidate() {
    setConsolidating(true)
    try {
      const res = await api.consolidate()
      const n = res.reflections?.length || 0
      message.success(
        n > 0 ? `整理完成，新增 ${n} 条洞察${res.summary ? '：' + res.summary : ''}` : '整理完成，暂未发现新的洞察',
      )
      load()
      onStatsChange()
    } catch (e) {
      message.error(String(e))
    } finally {
      setConsolidating(false)
    }
  }

  const shown = searchResults ?? items

  return (
    <div className="panel">
      <div className="panel-inner">
        <div className="panel-head">
          <div className="panel-title">长期记忆</div>
          <div className="panel-desc">
            记忆分四层：工作记忆（当前上下文）、情景记忆（发生过的事）、语义记忆（事实与偏好）、反思记忆（从事件中抽取的规律）。
            低重要度的记忆按遗忘曲线自然淡化，重要的几乎不衰减。
          </div>
        </div>

        {stats && (
          <div className="grid-4" style={{ marginBottom: 16 }}>
            <div className="metric">
              <div className="metric-label">活跃记忆</div>
              <div className="metric-value">{stats.total - stats.archived}</div>
              <div className="metric-sub">归档 {stats.archived}</div>
            </div>
            <div className="metric">
              <div className="metric-label">知识实体</div>
              <div className="metric-value">{stats.entities}</div>
              <div className="metric-sub">{stats.edges} 条关系</div>
            </div>
            <div className="metric">
              <div className="metric-label">记忆链接</div>
              <div className="metric-value">{stats.links}</div>
              <div className="metric-sub">语义相近自动连线</div>
            </div>
            <div className="metric">
              <div className="metric-label">平均重要度</div>
              <div className="metric-value">{(stats.avg_importance * 100).toFixed(0)}</div>
              <div className="metric-sub">
                {Object.entries(stats.by_kind || {})
                  .map(([k, v]) => `${KIND_LABEL[k] || k}${v}`)
                  .join(' · ')}
              </div>
            </div>
          </div>
        )}

        <div className="mem-toolbar">
          <Input
            className="mem-search"
            prefix={<SearchOutlined style={{ color: 'var(--text-3)' }} />}
            placeholder="按语义检索记忆，例如「他喝咖啡的习惯」"
            value={query}
            onChange={(e) => setQuery(e.target.value)}
            onPressEnter={search}
            allowClear
            onClear={() => setSearchResults(null)}
          />
          <Button onClick={search} loading={searching}>
            检索
          </Button>
          <div className="mem-toolbar-gap" />
          <Tooltip title="让模型回顾最近记忆，提炼洞察、合并冗余、遗忘过时的">
            <Button
              icon={<BulbOutlined />}
              loading={consolidating}
              onClick={doConsolidate}
            >
              巩固
            </Button>
          </Tooltip>
          <Tooltip title="新建记忆">
            <Button icon={<PlusOutlined />} onClick={() => setAddOpen(true)}>
              添加
            </Button>
          </Tooltip>
          <Tooltip title="刷新">
            <Button icon={<ReloadOutlined />} onClick={load} />
          </Tooltip>
        </div>

        <div style={{ display: 'flex', gap: 8, marginBottom: 14, flexWrap: 'wrap' }}>
          <Tooltip title="把所有记忆导出为 JSON，可用于备份或迁移">
            <Button
              size="small"
              icon={<ExportOutlined />}
              onClick={async () => {
                try {
                  const items = await api.exportMemories()
                  const blob = new Blob([JSON.stringify(items, null, 2)], {
                    type: 'application/json',
                  })
                  const a = document.createElement('a')
                  a.href = URL.createObjectURL(blob)
                  a.download = `jarvis-memories-${new Date().toISOString().slice(0, 10)}.json`
                  a.click()
                  URL.revokeObjectURL(a.href)
                  message.success(`已导出 ${items.length} 条记忆`)
                } catch (e) {
                  message.error(String(e))
                }
              }}
            >
              导出
            </Button>
          </Tooltip>
          <Tooltip title="从 JSON 文件导入记忆（自动去重合并）">
            <Button size="small" icon={<ImportOutlined />} onClick={() => importRef.current?.click()}>
              导入
            </Button>
          </Tooltip>
          <Tooltip title="让模型再检索一遍全部记忆，验证召回质量">
            <Button
              size="small"
              icon={<SearchOutlined />}
              onClick={async () => {
                const q = query.trim() || '用户'
                setQuery(q)
                await search()
              }}
            >
              体检
            </Button>
          </Tooltip>
          <input
            ref={importRef}
            type="file"
            accept=".json,application/json"
            style={{ display: 'none' }}
            onChange={async (e) => {
              const file = e.target.files?.[0]
              if (!file) return
              try {
                const text = await file.text()
                const items = JSON.parse(text)
                if (!Array.isArray(items)) throw new Error('文件格式应为记忆数组')
                const r = await api.importMemories(items)
                message.success(`已导入 ${r.imported} 条记忆`)
                load()
                onStatsChange()
              } catch (err) {
                message.error(String(err))
              } finally {
                e.target.value = ''
              }
            }}
          />
        </div>

        {searchResults !== null && (
          <div
            style={{
              marginBottom: 12,
              fontSize: 12,
              color: 'var(--text-3)',
              display: 'flex',
              justifyContent: 'space-between',
            }}
          >
            <span>
              检索「{query}」→ {searchResults.length} 条结果（按 relevance × importance × recency 排序）
            </span>
            <a style={{ fontSize: 12 }} onClick={() => setSearchResults(null)}>
              清除
            </a>
          </div>
        )}

        <Tabs
          activeKey={tab}
          onChange={setTab}
          size="small"
          items={[
            { key: 'all', label: `全部 ${tab === 'all' ? total : ''}` },
            ...KINDS.map((k) => ({ key: k, label: KIND_LABEL[k] })),
            { key: 'graph', label: '关联图' },
            { key: 'decay', label: '遗忘曲线' },
          ]}
          tabBarExtraContent={
            <span className="tabs-extra" style={{ fontSize: 11.5, color: 'var(--text-3)' }}>
              <span className="tabs-extra-label">含已归档</span>
              <Switch
                size="small"
                checked={showArchived}
                onChange={setShowArchived}
                style={{ marginLeft: 6 }}
              />
            </span>
          }
        />

        {tab === 'graph' ? (
          <GraphView graph={graph} onLoad={setGraph} />
        ) : tab === 'decay' ? (
          <DecayView data={decay} onLoad={setDecay} />
        ) : loading ? (
          <div style={{ padding: 50, textAlign: 'center' }}>
            <Spin />
          </div>
        ) : shown.length === 0 ? (
          <Empty
            description={
              searchResults !== null
                ? '没有检索到相关记忆'
                : '还没有记忆。多聊几次，它会自己记住重要的事。'
            }
            style={{ padding: 50 }}
          />
        ) : (
          <div style={{ display: 'flex', flexDirection: 'column', gap: 10 }}>
            {shown.map((m) => (
              <div className="mem-card" key={m.id}>
                <div className="mem-head">
                  <span className={`kind-tag kind-${m.kind}`}>{KIND_LABEL[m.kind] || m.kind}</span>
                  {m.pinned && (
                    <Tag color="blue" style={{ fontSize: 10, lineHeight: '16px', margin: 0 }}>
                      置顶
                    </Tag>
                  )}
                  {m.archived && (
                    <Tag style={{ fontSize: 10, lineHeight: '16px', margin: 0 }}>已归档</Tag>
                  )}
                  <span style={{ fontSize: 11, color: 'var(--text-3)' }}>
                    {fmtTime(m.created_at)}
                  </span>
                  <div style={{ flex: 1 }} />
                  <Tooltip title={m.pinned ? '取消置顶' : '置顶（不参与遗忘）'}>
                    <Button
                      type="text"
                      size="small"
                      icon={m.pinned ? <PushpinFilled /> : <PushpinOutlined />}
                      onClick={() => togglePin(m)}
                      style={{ color: m.pinned ? '#4da3ff' : 'var(--text-3)' }}
                    />
                  </Tooltip>
                  {!m.archived && (
                    <Tooltip title="归档（软删除）">
                      <Button
                        type="text"
                        size="small"
                        onClick={() => archive(m)}
                        style={{ color: 'var(--text-3)' }}
                      >
                        归档
                      </Button>
                    </Tooltip>
                  )}
                  <Popconfirm title="彻底删除这条记忆？" onConfirm={() => remove(m)}>
                    <Button
                      type="text"
                      size="small"
                      icon={<DeleteOutlined />}
                      style={{ color: 'var(--text-3)' }}
                    />
                  </Popconfirm>
                </div>
                <div className="mem-content">{m.content}</div>
                <div className="mem-foot">
                  <span style={{ display: 'flex', alignItems: 'center', gap: 5 }}>
                    重要度
                    <span className="imp-bar">
                      <span
                        className="imp-fill"
                        style={{ display: 'block', width: `${m.importance * 100}%`, height: '100%' }}
                      />
                    </span>
                    {m.importance.toFixed(2)}
                  </span>
                  <span>被想起 {m.access_count} 次</span>
                  {m.score !== undefined && (
                    <span style={{ color: '#8fdad8' }}>
                      匹配 {(m.score * 100).toFixed(0)}
                    </span>
                  )}
                  {(m.entities || []).slice(0, 5).map((e) => (
                    <span className="mem-entity" key={e}>
                      {e}
                    </span>
                  ))}
                  {m.source && <span style={{ marginLeft: 'auto' }}>{m.source}</span>}
                </div>
              </div>
            ))}
          </div>
        )}
      </div>

      <AddMemoryModal
        open={addOpen}
        onClose={() => setAddOpen(false)}
        onDone={() => {
          setAddOpen(false)
          load()
          onStatsChange()
        }}
      />
    </div>
  )
}

function AddMemoryModal({
  open,
  onClose,
  onDone,
}: {
  open: boolean
  onClose: () => void
  onDone: () => void
}) {
  const [form] = Form.useForm()
  const [saving, setSaving] = useState(false)

  return (
    <Modal
      title="添加一条记忆"
      open={open}
      onCancel={onClose}
      onOk={async () => {
        const v = await form.validateFields()
        setSaving(true)
        try {
          await api.createMemory(v)
          form.resetFields()
          onDone()
          message.success('已写入记忆')
        } catch (e) {
          message.error(String(e))
        } finally {
          setSaving(false)
        }
      }}
      confirmLoading={saving}
      okText="写入"
      cancelText="取消"
    >
      <Form form={form} layout="vertical" initialValues={{ kind: 'semantic', importance: 0.6 }}>
        <Form.Item name="kind" label="类型">
          <Select
            options={KINDS.map((k) => ({ value: k, label: KIND_LABEL[k] }))}
          />
        </Form.Item>
        <Form.Item
          name="content"
          label="内容"
          rules={[{ required: true, message: '请输入内容' }]}
          extra="写成独立可读的陈述句，未来的自己能直接看懂"
        >
          <Input.TextArea rows={3} placeholder="例如：用户每天早上要喝两杯不加糖的黑咖啡" />
        </Form.Item>
        <Form.Item name="importance" label="重要度">
          <Slider min={0} max={1} step={0.05} marks={{ 0: '琐事', 0.5: '一般', 1: '关键' }} />
        </Form.Item>
        <Form.Item name="pinned" label="置顶（不参与遗忘）" valuePropName="checked">
          <Switch />
        </Form.Item>
      </Form>
    </Modal>
  )
}

/** 力导向图的内存式实现：不引第三方库。 */
function GraphView({
  graph,
  onLoad,
}: {
  graph: GraphData | null
  onLoad: (g: GraphData) => void
}) {
  const [loading, setLoading] = useState(false)
  const svgRef = useRef<SVGSVGElement>(null)
  // 用实测 CSS 像素绘图：节点位置、字号、拖拽换算都不用再补偿缩放
  const { ref: wrapRef, size, sizeRef } = useElementSize<HTMLDivElement>({ w: 800, h: 420 })
  // tick 只用来触发重渲染，本身不被读取——用下划线接收保持严格模式干净。
  const [, setTick] = useState(0)
  const nodesRef = useRef<
    Map<string, { id: string; label: string; kind: string; x: number; y: number; vx: number; vy: number; r: number; isSelf: boolean }>
  >(new Map())
  const dragRef = useRef<{ id: string | null }>({ id: null })
  const [, force] = useState(0)

  useEffect(() => {
    if (graph) return
    setLoading(true)
    api
      .memoryGraph()
      .then((g) => onLoad(g))
      .catch((e) => message.error(String(e)))
      .finally(() => setLoading(false))
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [graph])

  const W = size.w
  const H = size.h

  // 视口/侧栏宽度变化时把节点夹回可视区，避免被挤出画面
  useEffect(() => {
    const { w: W2, h: H2 } = size
    for (const n of nodesRef.current.values()) {
      n.x = Math.max(24, Math.min(W2 - 24, n.x))
      n.y = Math.max(24, Math.min(H2 - 24, n.y))
    }
    force((x) => x + 1)
  }, [size])

  // 初始化节点位置（圆形分布 + 抖动，避免完全重叠）
  useEffect(() => {
    if (!graph) return
    const { w: W, h: H } = sizeRef.current
    const map = new Map<string, any>()
    const n = graph.nodes.length
    graph.nodes.forEach((node, i) => {
      const angle = (i / Math.max(1, n)) * Math.PI * 2
      const base = Math.min(W, H)
      const radius = base * 0.16 + (i % 5) * base * 0.055 + Math.random() * base * 0.04
      map.set(node.id, {
        id: node.id,
        label: node.label,
        kind: node.kind,
        isSelf: node.is_self,
        x: W / 2 + Math.cos(angle) * radius,
        y: H / 2 + Math.sin(angle) * radius,
        vx: 0,
        vy: 0,
        r: node.is_self ? 13 : Math.min(19, 7 + Math.log2(1 + node.mentions) * 2.2),
      })
    })
    nodesRef.current = map
    force((x) => x + 1)
  }, [graph])

  // 物理模拟：斥力 + 弹簧 + 中心引力
  useEffect(() => {
    if (!graph || graph.nodes.length === 0) return
    let raf = 0
    let iter = 0
    const nodes = () => Array.from(nodesRef.current.values())
    const step = () => {
      const ns = nodes()
      // 斥力 O(n²)，节点限制在几百，可接受
      for (let i = 0; i < ns.length; i++) {
        for (let j = i + 1; j < ns.length; j++) {
          const a = ns[i]
          const b = ns[j]
          let dx = b.x - a.x
          let dy = b.y - a.y
          let d2 = dx * dx + dy * dy
          if (d2 < 1) {
            dx = Math.random() - 0.5
            dy = Math.random() - 0.5
            d2 = 1
          }
          const d = Math.sqrt(d2)
          const f = 2600 / d2
          const fx = (dx / d) * f
          const fy = (dy / d) * f
          a.vx -= fx
          a.vy -= fy
          b.vx += fx
          b.vy += fy
        }
      }
      // 边弹簧
      const edges = graph.edges
      for (const e of edges) {
        const a = nodesRef.current.get(e.source)
        const b = nodesRef.current.get(e.target)
        if (!a || !b) continue
        const dx = b.x - a.x
        const dy = b.y - a.y
        const d = Math.max(1, Math.hypot(dx, dy))
        const target = 88
        const f = (d - target) * 0.026
        const fx = (dx / d) * f
        const fy = (dy / d) * f
        a.vx += fx
        a.vy += fy
        b.vx -= fx
        b.vy -= fy
      }
      // 中心引力 + 阻尼 + 边界
      for (const n of ns) {
        n.vx += (W / 2 - n.x) * 0.0016
        n.vy += (H / 2 - n.y) * 0.0022
        n.vx *= 0.86
        n.vy *= 0.86
        n.x = Math.max(24, Math.min(W - 24, n.x + n.vx))
        n.y = Math.max(24, Math.min(H - 24, n.y + n.vy))
      }
      setTick((t) => t + 1)
      iter++
      if (iter < 320) raf = requestAnimationFrame(step)
    }
    raf = requestAnimationFrame(step)
    return () => cancelAnimationFrame(raf)
  }, [graph, W, H])

  function onPointerMove(e: React.PointerEvent<SVGSVGElement>) {
    const id = dragRef.current.id
    if (!id) return
    const svg = svgRef.current
    if (!svg) return
    const rect = svg.getBoundingClientRect()
    const x = ((e.clientX - rect.left) / rect.width) * W
    const y = ((e.clientY - rect.top) / rect.height) * H
    const n = nodesRef.current.get(id)
    if (n) {
      n.x = x
      n.y = y
      n.vx = 0
      n.vy = 0
      setTick((t) => t + 1)
    }
  }

  const nodes = Array.from(nodesRef.current.values())

  if (loading) {
    return (
      <div style={{ padding: 60, textAlign: 'center' }}>
        <Spin />
      </div>
    )
  }
  if (!graph || graph.nodes.length === 0) {
    return (
      <Empty
        description="还没有实体关系。多聊几次，这里会形成一张关于你的知识网络。"
        style={{ padding: 50 }}
      />
    )
  }

  const KIND_COLOR: Record<string, string> = {
    person: '#4da3ff',
    project: '#7c5cff',
    place: '#35d07f',
    org: '#ffb454',
    concept: '#3ddad7',
    thing: '#8fa0b8',
  }

  return (
    <div>
      <div className="graph-wrap" ref={wrapRef}>
        <svg
          ref={svgRef}
          className="graph-svg"
          viewBox={`0 0 ${W} ${H}`}
          preserveAspectRatio="none"
          onPointerMove={onPointerMove}
          onPointerUp={() => (dragRef.current.id = null)}
          onPointerLeave={() => (dragRef.current.id = null)}
        >
          {graph.edges.map((e, i) => {
            const a = nodesRef.current.get(e.source)
            const b = nodesRef.current.get(e.target)
            if (!a || !b) return null
            const mx = (a.x + b.x) / 2
            const my = (a.y + b.y) / 2
            return (
              <g key={i}>
                <line
                  x1={a.x}
                  y1={a.y}
                  x2={b.x}
                  y2={b.y}
                  stroke="rgba(77,163,255,.19)"
                  strokeWidth={1}
                />
                <text
                  x={mx}
                  y={my - 3}
                  fill="#5c6b80"
                  fontSize={8.5}
                  textAnchor="middle"
                  style={{ pointerEvents: 'none', userSelect: 'none' }}
                >
                  {e.label}
                </text>
              </g>
            )
          })}
          {nodes.map((n) => {
            const color = KIND_COLOR[n.kind] || '#8fa0b8'
            return (
              <g key={n.id}>
                <circle
                  cx={n.x}
                  cy={n.y}
                  r={n.r + 7}
                  fill={color}
                  opacity={0.1}
                  style={{ pointerEvents: 'none' }}
                />
                <circle
                  cx={n.x}
                  cy={n.y}
                  r={n.r}
                  fill={n.isSelf ? 'url(#selfGrad)' : color}
                  fillOpacity={n.isSelf ? 1 : 0.72}
                  stroke={color}
                  strokeWidth={1.4}
                  style={{ cursor: 'grab' }}
                  onPointerDown={(e) => {
                    dragRef.current.id = n.id
                    ;(e.target as Element).setPointerCapture?.(e.pointerId)
                  }}
                />
                <text
                  x={n.x}
                  y={n.y + n.r + 12}
                  fill="#8fa0b8"
                  fontSize={10}
                  textAnchor="middle"
                  style={{ pointerEvents: 'none', userSelect: 'none' }}
                >
                  {n.label.length > 10 ? n.label.slice(0, 10) + '…' : n.label}
                </text>
              </g>
            )
          })}
          <defs>
            <radialGradient id="selfGrad">
              <stop offset="0%" stopColor="#b8e0ff" />
              <stop offset="100%" stopColor="#4da3ff" />
            </radialGradient>
          </defs>
        </svg>
      </div>
      <div style={{ marginTop: 10, fontSize: 11.5, color: 'var(--text-3)' }}>
        节点大小 = 提及次数。拖动节点可以手动调整布局。<span style={{ marginLeft: 12 }}>
          {graph.nodes.length} 个实体 · {graph.edges.length} 条关系
        </span>
      </div>
    </div>
  )
}

function DecayView({
  data,
  onLoad,
}: {
  data: { points: DecayPoint[]; will_archive: number } | null
  onLoad: (d: any) => void
}) {
  const [loading, setLoading] = useState(false)
  useEffect(() => {
    if (data) return
    setLoading(true)
    api
      .memoryDecay()
      .then(onLoad)
      .catch((e) => message.error(String(e)))
      .finally(() => setLoading(false))
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [data])

  if (!data) {
    if (!loading) return <Empty description="遗忘曲线加载失败" style={{ padding: 50 }} />
    return (
      <div style={{ padding: 60, textAlign: 'center' }}>
        <Spin />
      </div>
    )
  }
  if ((data.points?.length ?? 0) === 0) return <Empty description="暂无记忆" style={{ padding: 50 }} />

  return (
    <div>
      <div
        style={{
          marginBottom: 14,
          padding: '10px 13px',
          borderRadius: 9,
          background: 'rgba(255,180,84,.07)',
          border: '1px solid rgba(255,180,84,.2)',
          fontSize: 12,
          lineHeight: 1.75,
          color: '#c8b48f',
        }}
      >
        保留率 = exp(−天数 / 稳定性)，稳定性随重要度指数增长、随访问次数线性增长。
        当前有 <b style={{ color: '#ffc98a' }}>{data.will_archive}</b> 条记忆低于归档阈值，
        它们会在下次巩固时被归档（不删除，可恢复）。
      </div>
      <div style={{ display: 'flex', flexDirection: 'column', gap: 8 }}>
        {data.points.map((p) => (
          <div
            key={p.id}
            className="decay-row"
          >
            <div style={{ width: 90, flex: 'none' }}>
              <div style={{ height: 5, background: 'var(--bg-3)', borderRadius: 3, overflow: 'hidden' }}>
                <div
                  style={{
                    height: '100%',
                    width: `${p.retention * 100}%`,
                    background:
                      p.retention > 0.6
                        ? 'linear-gradient(90deg,#35d07f,#3ddad7)'
                        : p.retention > 0.25
                          ? 'linear-gradient(90deg,#ffb454,#35d07f)'
                          : 'linear-gradient(90deg,#ff6b81,#ffb454)',
                    borderRadius: 3,
                  }}
                />
              </div>
              <div
                style={{
                  fontSize: 10.5,
                  color: 'var(--text-3)',
                  marginTop: 4,
                  fontVariantNumeric: 'tabular-nums',
                }}
              >
                保留 {pct(p.retention)}
              </div>
            </div>
            <span className={`kind-tag kind-${p.kind}`} style={{ flex: 'none' }}>
              {KIND_LABEL[p.kind] || p.kind}
            </span>
            <span className="decay-content">{p.content}</span>
            <span style={{ fontSize: 11, color: 'var(--text-3)', flex: 'none' }}>
              imp {p.importance.toFixed(2)} · 访问 {p.access_count}
            </span>
          </div>
        ))}
      </div>
    </div>
  )
}
