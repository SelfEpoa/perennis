import { useEffect, useMemo, useRef, useState } from 'react'
import {
  Button,
  Empty,
  Input,
  Modal,
  Pagination,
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
  ZoomInOutlined,
  ZoomOutOutlined,
  AimOutlined,
  ArrowsAltOutlined,
  ShrinkOutlined,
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
const PAGE_SIZE = 50

export default function MemoryPanel({ stats, onStatsChange }: Props) {
  const [tab, setTab] = useState('all')
  const [items, setItems] = useState<Memory[]>([])
  const [total, setTotal] = useState(0)
  const [page, setPage] = useState(1)
  const [revision, setRevision] = useState(0)
  const [loading, setLoading] = useState(false)
  const [query, setQuery] = useState('')
  const [submittedQuery, setSubmittedQuery] = useState('')
  const [showArchived, setShowArchived] = useState(false)
  const [addOpen, setAddOpen] = useState(false)
  const [decay, setDecay] = useState<{ points: DecayPoint[]; will_archive: number } | null>(null)
  const [graph, setGraph] = useState<GraphData | null>(null)
  const [consolidating, setConsolidating] = useState(false)
  const importRef = useRef<HTMLInputElement>(null)

  useEffect(() => {
    if (tab === 'graph' || tab === 'decay') return
    let cancelled = false
    const kind = KINDS.includes(tab) ? tab : undefined
    setLoading(true)
    const request = submittedQuery
      ? api.searchMemories(submittedQuery, 20, kind).then(items => ({ items, total: items.length }))
      : api.listMemories({ kind, archived: showArchived, limit: PAGE_SIZE, offset: (page - 1) * PAGE_SIZE })
    request.then(res => {
      if (cancelled) return
      if (!submittedQuery && page > 1 && !res.items.length) {
        setPage(Math.max(1, Math.ceil(res.total / PAGE_SIZE)))
        return
      }
      setItems(res.items)
      setTotal(res.total)
    }).catch(e => {
      if (cancelled) return
      setItems([])
      setTotal(0)
      message.error(String(e))
    }).finally(() => {
      if (!cancelled) setLoading(false)
    })
    return () => { cancelled = true }
  }, [tab, showArchived, page, revision, submittedQuery])

  function load() {
    setRevision(value => value + 1)
  }

  function search(text: string) {
    if (tab === 'graph' || tab === 'decay') setTab('all')
    setQuery(text)
    setSubmittedQuery(text.trim())
    setPage(1)
    load()
  }

  async function togglePin(m: Memory) {
    try {
      await api.updateMemory(m.id, { pinned: !m.pinned })
      load()
    } catch (e) {
      message.error(String(e))
    }
  }

  async function remove(m: Memory) {
    await api.deleteMemory(m.id)
    message.success('已删除')
    load()
    onStatsChange()
  }

  async function toggleArchive(m: Memory) {
    try {
      await api.updateMemory(m.id, { archived: !m.archived })
      message.success(m.archived ? '已恢复记忆' : '已归档，可在“含已归档”中恢复')
      load()
      onStatsChange()
    } catch (e) {
      message.error(String(e))
    }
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
            placeholder="检索活跃记忆，例如「他喝咖啡的习惯」"
            value={query}
            onChange={(e) => setQuery(e.target.value)}
            onPressEnter={() => search(query)}
            allowClear
            onClear={() => search('')}
          />
          <Button onClick={() => search(query)} loading={loading && !!submittedQuery}>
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
          <Tooltip title="从 JSON 备份导入记忆，跳过已有的记录">
            <Button size="small" icon={<ImportOutlined />} onClick={() => importRef.current?.click()}>
              导入
            </Button>
          </Tooltip>
          <Tooltip title="让模型再检索一遍全部记忆，验证召回质量">
            <Button
              size="small"
              icon={<SearchOutlined />}
              onClick={() => search(query.trim() || '用户')}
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

        {submittedQuery && (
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
              检索活跃记忆「{submittedQuery}」{loading ? '…' : ` · ${items.length} 条结果`}
            </span>
            <a style={{ fontSize: 12 }} onClick={() => search('')}>
              清除
            </a>
          </div>
        )}

        <Tabs
          activeKey={tab}
          onChange={key => {
            setTab(key)
            setPage(1)
            if (key === 'graph' || key === 'decay') setSubmittedQuery('')
          }}
          size="small"
          items={[
            { key: 'all', label: `全部 ${tab === 'all' && !submittedQuery ? total : ''}` },
            ...KINDS.map((k) => ({ key: k, label: KIND_LABEL[k] })),
            { key: 'graph', label: '关联图' },
            { key: 'decay', label: '遗忘曲线' },
          ]}
          tabBarExtraContent={
            tab !== 'graph' && tab !== 'decay' && <span className="tabs-extra" style={{ fontSize: 11.5, color: 'var(--text-3)' }}>
              <span className="tabs-extra-label">含已归档</span>
              <Switch
                size="small"
                aria-label="含已归档"
                checked={showArchived && !submittedQuery}
                onChange={checked => {
                  setShowArchived(checked)
                  search('')
                }}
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
        ) : items.length === 0 ? (
          <Empty
            description={
              submittedQuery
                ? '没有检索到相关记忆'
                : '还没有记忆。多聊几次，它会自己记住重要的事。'
            }
            style={{ padding: 50 }}
          />
        ) : (
          <div style={{ display: 'flex', flexDirection: 'column', gap: 10 }}>
            {total > PAGE_SIZE && !submittedQuery && (
              <Pagination
                size="small"
                current={page}
                pageSize={PAGE_SIZE}
                total={total}
                showSizeChanger={false}
                onChange={setPage}
              />
            )}
            {items.map((m) => (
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
                  <Tooltip title={m.archived ? '恢复后可在对话中再次想起' : '归档后可随时恢复'}>
                    <Button
                      type="text"
                      size="small"
                      onClick={() => toggleArchive(m)}
                      style={{ color: m.archived ? 'var(--accent)' : 'var(--text-3)' }}
                    >
                      {m.archived ? '恢复' : '归档'}
                    </Button>
                  </Tooltip>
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
  const { ref: wrapRef, size } = useElementSize<HTMLDivElement>({ w: 800, h: 420 })
  // tick 只用来触发重渲染，本身不被读取——用下划线接收保持严格模式干净。
  const [, setTick] = useState(0)
  const [, force] = useState(0)

  type GNode = {
    id: string
    label: string
    kind: string
    mentions: number
    x: number
    y: number
    vx: number
    vy: number
    r: number
    isSelf: boolean
  }
  // 节点坐标是**世界坐标**，不再被视口尺寸裁切：
  // 缩放进来看细节、拉远看全局，都靠这一个坐标系。
  const nodesRef = useRef<Map<string, GNode>>(new Map())
  const worldRef = useRef({ w: 900, h: 620 })
  const dragRef = useRef<{
    node: string | null
    panning: boolean
    px: number
    py: number
    // moved：按下后位移超过阈值才算「拖」；没动就是「点」，用来切聚焦。
    moved: boolean
  }>({ node: null, panning: false, px: 0, py: 0, moved: false })
  // 视图变换：屏幕坐标 = 世界坐标 * k + t
  const viewRef = useRef({ k: 1, tx: 0, ty: 0 })
  const [view, setView] = useState(viewRef.current)
  // userTouched：用户自己动过缩放/平移（或拖过节点）。
  // 动过之后布局收敛时**不能再自动适配**，否则用户刚放大到某个节点，
  // 一收敛视角就被抢回去——那是最让人恼火的一种「自作主张」。
  const userTouchedRef = useRef(false)
  // 视口尺寸放进 ref：fit / zoomAt 会被只依赖 [graph, W, H] 的物理循环与
  // 事件监听器调用，直接闭包捕获 W/H 会拿到注册那一刻的旧值（首次还是
  // 800×420 的估值），于是「自适应」算出来的比例永远是错的。
  const vpRef = useRef({ w: 800, h: 420 })
  // 高亮：鼠标悬停优先，其次是点选住的节点。只有它和直连邻居保持明亮，
  // 其余淡出。几十上百个节点糊成一团时，这是最快的「只看这一条线」手段。
  const [hover, setHover] = useState<string | null>(null)
  const [focus, setFocus] = useState<string | null>(null)
  // activeRef：fit 在物理循环/事件回调里跑，闭包里的 hover/focus 可能是旧值，
  // 而「关系标签是否画」又依赖它，所以再存一份最新的。
  const activeRef = useRef<string | null>(null)
  // graphRef：fit 在物理循环的回调里被调，闭包里可能拿到旧的 graph
  // （StrictMode 下 effect 会跑两遍），所以再存一份最新值。
  const graphRef = useRef<GraphData | null>(graph)
  graphRef.current = graph
  // edgeGroups：同一对节点之间的多条关系（方向无关），用于把标签
  // 沿边分散——它们的中点完全重合，全画在中点上就是 9 个词堆在同一像素。
  //
  // 必须用 useMemo 而不是「useEffect + ref」：ref 变化不触发重渲染，
  // 实测过那个错误做法——首帧读到空 Map（idx=-1 → 全不偏移），
  // effect 跑完即使 write 了 ref 也不会重画，于是偏移永远不生效
  // （量化证据：同组标签最近距离 0~0.9px）。
  const edgeGroups = useMemo(() => {
    const m = new Map<string, GraphData['edges']>()
    for (const e of graph?.edges ?? []) {
      const k = edgeKey(e)
      const cur = m.get(k)
      if (cur) cur.push(e)
      else m.set(k, [e])
    }
    return m
  }, [graph])
  // expanded：把图撑到接近整屏高度。窗口小又节点多的时候，这是最直接的
  // 「不挤」手段——缩放只能让内容变小，撑大视口才是真的多给地方。
  const [expanded, setExpanded] = useState(false)

  const applyView = (v: { k: number; tx: number; ty: number }) => {
    viewRef.current = v
    setView(v)
  }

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
  vpRef.current = { w: W, h: H }

  /** 世界尺寸随节点数增长，否则几十个节点挤在 800px 里必然糊成一团。 */
  const worldSize = (n: number) => {
    const side = Math.max(560, Math.sqrt(Math.max(n, 1)) * 150)
    return { w: Math.round(side * 1.4), h: Math.round(side) }
  }

  // 初始化节点位置（圆形分布 + 抖动，避免完全重叠）
  useEffect(() => {
    if (!graph) return
    const world = worldSize(graph.nodes.length)
    worldRef.current = world
    const map = new Map<string, GNode>()
    const n = graph.nodes.length
    graph.nodes.forEach((node, i) => {
      const angle = (i / Math.max(1, n)) * Math.PI * 2
      const base = Math.min(world.w, world.h)
      const radius = base * 0.16 + (i % 5) * base * 0.06 + Math.random() * base * 0.05
      map.set(node.id, {
        id: node.id,
        label: node.label,
        kind: node.kind,
        mentions: node.mentions,
        isSelf: node.is_self,
        x: world.w / 2 + Math.cos(angle) * radius,
        y: world.h / 2 + Math.sin(angle) * radius,
        vx: 0,
        vy: 0,
        r: node.is_self ? 13 : Math.min(19, 7 + Math.log2(1 + node.mentions) * 2.2),
      })
    })
    nodesRef.current = map
    userTouchedRef.current = false
    viewRef.current = { k: 1, tx: 0, ty: 0 }
    setView(viewRef.current)
    setFocus(null)
    force((x) => x + 1)
  }, [graph])

  /**
   * 标签的可见文字（和渲染时保持同一套截断规则）。
   * fit 必须把文字宽度算进去：节点的 bbox 只有圆点，名字画在圆点下方且
   * 明显更宽，只按圆点适配的话左右两侧的名字会被视口边缘切掉。
   */
  const visibleLabel = (label: string) => (label.length > 10 ? label.slice(0, 10) + '…' : label)
  /** 估算标签在屏幕上的宽度：中日韩字符约 1em，西文字符约 0.55em。 */
  const labelScreenWidth = (label: string, fontPx = 10) => {
    let em = 0
    for (const ch of visibleLabel(label)) {
      const c = ch.codePointAt(0) || 0
      em += c > 0x2e80 ? 1 : ch === ' ' ? 0.35 : 0.55
    }
    return em * fontPx
  }

  /**
   * 关系标签的位置。
   *
   * 两个问题一起解：
   *
   * 1. **同一对节点之间的多条关系**（`用户→贾维斯` 9 条、`用户→k8s 面板` 3 条）
   *    中点完全重合，全画在中点就是 9 个词堆在一个像素上。
   *    做法：沿边均分到 (i+1)/(n+1)（只有一条时仍放 0.5）。
   *
   * 2. **标签不应压在自己的线上**。以前把标签放在线上（只往上抬 3px），
   *    字的下半截与线重叠——字的空隙里会露出线，看上去就是「字被划穿了」。
   *    即使给文字加了底色描边，也只是把线切断，观感仍然像是在线上写小字。
   *    现在把标签整体抬到线的**上方**（屏幕上 7px，足够离开字的下伸部），
   *    并用一个很短的引线（leader）从标签底边连到线，保证「这个词属于这条线」
   *    仍然一目了然。（引线在渲染层画，不在这个函数里。）
   *
   * 偏移量都按**屏幕像素**给（除 k 换算成世界坐标），和字号同一套逻辑。
   */
  const edgeLabelPos = (e: { source: string; target: string; label: string }) => {
    const a = nodesRef.current.get(e.source)
    const b = nodesRef.current.get(e.target)
    if (!a || !b) return null
    const group = edgeGroups.get(edgeKey(e)) ?? []
    const idx = group.findIndex(
      (x) => x.source === e.source && x.target === e.target && x.label === e.label,
    )
    const i = idx < 0 ? 0 : idx
    const n = Math.max(1, group.length)
    const dx = b.x - a.x
    const dy = b.y - a.y
    const len = Math.max(1, Math.hypot(dx, dy))
    // 沿线位置：一条边就放正中，多条边均分（避开两端的圆点与名字）
    const t = n === 1 ? 0.5 : (i + 1) / (n + 1)
    // 多条边时再沿法向交替错开，避免短边上两个长标签仍然相撞。
    const cross = n === 1 ? 0 : (i % 2 === 0 ? -1 : 1) * Math.ceil((i + 1) / 2) * 0.5
    const crossStep = (n === 1 ? 0 : 13) / view.k
    // 「抬离线」的量：屏幕 7px。注意方向要取**屏上朝上**的一侧——
    // 法向 (-dy, dx) 的符号随边的方向翻转，不能直接用，否则有些边的标签
    // 会跑到线的下方（GG 字面就贴在线上）。所以按屏幕 y 取「朝上」那个法向。
    const nx = -dy / len
    const ny = dx / len
    // 法向的「朝上」版本：屏幕上 y 越小越靠上。
    const up = ny > 0 ? -1 : 1
    const lift = 7 / view.k
    // 锚点：这条边在 t 处的那一点（线段本身）。
    const ax = a.x + dx * t
    const ay = a.y + dy * t
    // 标签相对线的位移：先按组错开，再整体往屏幕上方抬。
    const ox = nx * cross * crossStep
    const oy = ny * cross * crossStep
    return {
      x: ax + ox + nx * up * lift,
      y: ay + oy + ny * up * lift,
      // 引线的两端：标签底边中点 → 线上锚点。
      ax,
      ay,
    }
  }

  /**
   * 某个缩放下会画出名字的节点集合。
   * 拉远（k 小）时只留提及次数靠前的，放大后才把名字全放出来——
   * 否则几十个名字重成一团，反而什么也读不出来。
   */
  const namedAt = (k: number) => {
    const all = Array.from(nodesRef.current.values())
    const ranked = [...all].sort((a, b) => b.mentions - a.mentions).map((n) => n.id)
    const max =
      k < 0.45
        ? Math.max(8, Math.round(all.length * 0.2))
        : k < 0.8
          ? Math.max(16, Math.round(all.length * 0.6))
          : all.length
    return new Set(ranked.slice(0, Math.max(1, max)))
  }

  /** 把全部节点装进视口。 */
  const fit = () => {
    const ns = Array.from(nodesRef.current.values())
    const { w: VW, h: VH } = vpRef.current
    if (ns.length === 0 || VW <= 0 || VH <= 0) return
    // 留白必须按**屏幕像素**算，不能按世界坐标：
    // 标签字号是「屏幕尺寸恒定」的（fontSize = 10/k），世界坐标里预留多少
    // 到了屏幕上会乘上 k——k<1 时预留跟着缩水，最底下一排名字就被裁掉。
    // 实测过：只按圆点算时 fillH 104%、底部与左右各有节点被切。
    const padX = 26
    const padTop = 46 // 给左上角工具条让位（工具条高约 34）
    const padBottom = 34
    const availW = Math.max(40, VW - padX * 2)
    const availH = Math.max(40, VH - padTop - padBottom)
    // 标签宽度是屏幕像素，换成世界坐标要除以 k；而 k 又要靠 bbox 算，
    // 所以迭代两次收敛：先用 k=1 估一版，再用估出来的 k 修正。
    const measure = (k: number) => {
      let minX = Infinity
      let minY = Infinity
      let maxX = -Infinity
      let maxY = -Infinity
      // 只算「这个缩放下真的会画出来」的文字：拉远时按提及次数只留一部分名字，
      // 把没画的名字也算进 bbox 会让自适应以为很宽，于是越缩越小、白留一圈空。
      const named = namedAt(k)
      for (const n of ns) {
        const hw = named.has(n.id) ? labelScreenWidth(n.label) / k / 2 : 0
        const halfW = Math.max(n.r + 7, hw)
        minX = Math.min(minX, n.x - halfW)
        maxX = Math.max(maxX, n.x + halfW)
        minY = Math.min(minY, n.y - n.r - 10) // 光晕也留一点
        // 文字基线在圆点下方 n.r + 12/k，再加一个字高
        maxY = Math.max(maxY, n.y + n.r + (named.has(n.id) ? 12 / k + 10 / k : 4))
      }
      // 关系标签只在 k≥0.55 时渲染，它们画在边的中点上，比节点名字小，
      // 但同样会被视口边缘切掉，所以也算进来。
      if (k >= 0.55 && graphRef.current) {
        // 关系标签只在与聚焦节点相连时才画（见渲染部分），所以这里也一样。
        const focusID = activeRef.current
        for (const e of graphRef.current.edges) {
          const a = nodesRef.current.get(e.source)
          const b = nodesRef.current.get(e.target)
          if (!a || !b) continue
          if (focusID && e.source !== focusID && e.target !== focusID) continue
          const halfW = labelScreenWidth(e.label, 9.5) / k / 2
          // 和渲染用同一个位置算法：多条关系时标签沿边分散 + 往法向错开，
          // 只用中点会把 bbox 估窄，于是底部/两侧的标签被视口切掉。
          const lp = edgeLabelPos(e)
          const mx = lp ? lp.x : (a.x + b.x) / 2
          const my = lp ? lp.y : (a.y + b.y) / 2
          minX = Math.min(minX, mx - halfW)
          maxX = Math.max(maxX, mx + halfW)
          // 标签基线现在是 my，行框在基线上 11 / 下 3（与碰撞盒一致）。
          minY = Math.min(minY, my - 11 / k)
          maxY = Math.max(maxY, my + 3 / k)
        }
      }
      return {
        minX,
        minY,
        maxX,
        maxY,
        bw: Math.max(1, maxX - minX),
        bh: Math.max(1, maxY - minY),
      }
    }
    const first = measure(1)
    let k = clamp(Math.min(availW / first.bw, availH / first.bh), 0.12, 3)
    for (let i = 0; i < 2; i++) {
      const b = measure(k)
      k = clamp(Math.min(availW / b.bw, availH / b.bh), 0.12, 3)
    }
    const b = measure(k)
    // 垂直方向：内容比可用高度矮时居中，否则从上留白处开始。
    const extraY = Math.max(0, availH - k * b.bh)
    applyView({
      k,
      tx: (VW - k * (b.minX + b.maxX)) / 2,
      ty: padTop + extraY / 2 - k * b.minY,
    })
  }

  /** 把某一个节点放到视口正中并放大，看细节用。 */
  const zoomToNode = (id: string) => {
    const n = nodesRef.current.get(id)
    const { w: VW, h: VH } = vpRef.current
    if (!n || VW <= 0 || VH <= 0) return
    const k = clamp(Math.max(viewRef.current.k, 1.5), 0.12, 6)
    userTouchedRef.current = true
    applyView({ k, tx: VW / 2 - k * n.x, ty: VH / 2 - k * n.y })
  }

  /** 跳到指定缩比，以视口中心为锚点。滑杆与快捷键都走这里。 */
  const setZoom = (k: number) => {
    const { w: VW, h: VH } = vpRef.current
    const v = viewRef.current
    const next = clamp(k, 0.12, 6)
    userTouchedRef.current = true
    applyView({
      k: next,
      tx: VW / 2 - (VW / 2 - v.tx) * (next / v.k),
      ty: VH / 2 - (VH / 2 - v.ty) * (next / v.k),
    })
  }

  /** 以指定屏幕点为锚点缩放（默认视口中心）。 */
  const zoomAt = (factor: number, cx?: number, cy?: number) => {
    const { w: VW, h: VH } = vpRef.current
    const px = cx ?? VW / 2
    const py = cy ?? VH / 2
    const v = viewRef.current
    const k = clamp(v.k * factor, 0.12, 6)
    const ratio = k / v.k
    userTouchedRef.current = true
    applyView({ k, tx: px - (px - v.tx) * ratio, ty: py - (py - v.ty) * ratio })
  }

  // 物理模拟：斥力 + 弹簧 + 中心引力（全在世界坐标里跑）
  useEffect(() => {
    if (!graph || graph.nodes.length === 0) return
    let raf = 0
    let iter = 0
    const world = worldRef.current
    const step = () => {
      const ns = Array.from(nodesRef.current.values())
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
          const f = 4200 / d2
          const fx = (dx / d) * f
          const fy = (dy / d) * f
          a.vx -= fx
          a.vy -= fy
          b.vx += fx
          b.vy += fy
        }
      }
      // 边弹簧
      for (const e of graph.edges) {
        const a = nodesRef.current.get(e.source)
        const b = nodesRef.current.get(e.target)
        if (!a || !b) continue
        const dx = b.x - a.x
        const dy = b.y - a.y
        const d = Math.max(1, Math.hypot(dx, dy))
        const target = 110
        const f = (d - target) * 0.03
        const fx = (dx / d) * f
        const fy = (dy / d) * f
        a.vx += fx
        a.vy += fy
        b.vx -= fx
        b.vy -= fy
      }
      // 中心引力 + 阻尼 + 世界边界
      for (const n of ns) {
        n.vx += (world.w / 2 - n.x) * 0.0014
        n.vy += (world.h / 2 - n.y) * 0.0018
        n.vx *= 0.86
        n.vy *= 0.86
        n.x = clamp(n.x + n.vx, 24, world.w - 24)
        n.y = clamp(n.y + n.vy, 24, world.h - 24)
      }
      setTick((t) => t + 1)
      iter++
      if (iter < 320) {
        raf = requestAnimationFrame(step)
      } else if (!userTouchedRef.current) {
        // 布局收敛后自动适配一次视口，打开就能看到全局。
        // 但用户已经动过视角的话绝不能抢回来。
        fit()
      }
    }
    raf = requestAnimationFrame(step)
    return () => cancelAnimationFrame(raf)
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [graph])

  // 视口尺寸变化时重新适配（useElementSize 的初始值是 800×420 的估值，
  // 拿到真实尺寸后必须重算，否则一手打开就是「挤在左上角」）。
  useEffect(() => {
    if (W > 0 && H > 0 && nodesRef.current.size > 0 && !userTouchedRef.current) fit()
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [W, H])

  // 滚轮缩放必须是非 passive 监听，否则 preventDefault 会被浏览器忽略，
  // 页面会跟着一起滚。React 的 onWheel 在根节点上是 passive 的。
  // 触控板的捏合会被浏览器翻译成「带 ctrlKey 的 wheel」，同一套逻辑就能处理，
  // 只是捏合要更跟手一点，所以系数单独调大。
  useEffect(() => {
    const svg = svgRef.current
    if (!svg) return
    const onWheel = (e: WheelEvent) => {
      e.preventDefault()
      const rect = svg.getBoundingClientRect()
      const cx = ((e.clientX - rect.left) / rect.width) * (rect.width || 1)
      const cy = ((e.clientY - rect.top) / rect.height) * (rect.height || 1)
      const delta = e.deltaMode === 1 ? e.deltaY * 16 : e.deltaY
      zoomAt(Math.exp(-delta * (e.ctrlKey ? 0.006 : 0.0016)), cx, cy)
    }
    svg.addEventListener('wheel', onWheel, { passive: false })
    return () => svg.removeEventListener('wheel', onWheel)
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [W, H])

  // 键盘缩放：图拿到焦点后 + - 0 1 可用，方向键平移。
  // 只在 svg 自己身上生效（e.target !== currentTarget 就退出），不抢整页按键。
  function onGraphKeyDown(e: React.KeyboardEvent<SVGSVGElement>) {
    if (e.target !== e.currentTarget) return
    if (e.key === '+' || e.key === '=' || e.key === 'Add') {
      e.preventDefault()
      zoomAt(1.25)
      return
    }
    if (e.key === '-' || e.key === '_' || e.key === 'Subtract') {
      e.preventDefault()
      zoomAt(0.8)
      return
    }
    if (e.key === '0') {
      e.preventDefault()
      fit()
      return
    }
    if (e.key === '1') {
      e.preventDefault()
      setZoom(1)
      return
    }
    const step = 60
    const dir: Record<string, [number, number]> = {
      ArrowLeft: [step, 0],
      ArrowRight: [-step, 0],
      ArrowUp: [0, step],
      ArrowDown: [0, -step],
    }
    const d = dir[e.key]
    if (d) {
      e.preventDefault()
      const v = viewRef.current
      userTouchedRef.current = true
      applyView({ k: v.k, tx: v.tx + d[0], ty: v.ty + d[1] })
    }
  }

  /** 屏幕坐标 → 世界坐标。 */
  const toWorld = (clientX: number, clientY: number) => {
    const svg = svgRef.current
    const v = viewRef.current
    if (!svg) return { x: 0, y: 0 }
    const rect = svg.getBoundingClientRect()
    return {
      x: (clientX - rect.left - v.tx) / v.k,
      y: (clientY - rect.top - v.ty) / v.k,
    }
  }

  function onPointerDownBg(e: React.PointerEvent<SVGSVGElement>) {
    // 只有点在空白处才平移；点节点由节点自己处理。
    if (dragRef.current.node) return
    dragRef.current.panning = true
    dragRef.current.px = e.clientX
    dragRef.current.py = e.clientY
    ;(e.currentTarget as Element).setPointerCapture?.(e.pointerId)
  }

  function onPointerMove(e: React.PointerEvent<SVGSVGElement>) {
    const d = dragRef.current
    if (d.node) {
      // 超过 3px 才算真拖，否则会被当成「手料了一下」——不能因此取消点选。
      if (Math.hypot(e.clientX - d.px, e.clientY - d.py) > 3) d.moved = true
      const p = toWorld(e.clientX, e.clientY)
      const n = nodesRef.current.get(d.node)
      if (n) {
        n.x = p.x
        n.y = p.y
        n.vx = 0
        n.vy = 0
        if (d.moved) userTouchedRef.current = true
        setTick((t) => t + 1)
      }
      return
    }
    if (!d.panning) return
    const v = viewRef.current
    userTouchedRef.current = true
    applyView({
      k: v.k,
      tx: v.tx + (e.clientX - d.px),
      ty: v.ty + (e.clientY - d.py),
    })
    d.px = e.clientX
    d.py = e.clientY
  }

  function endDrag() {
    dragRef.current.node = null
    dragRef.current.panning = false
  }

  // 邻接表：高亮时需要知道「谁和谁直接相连」。几十到几百条边，每次渲染重算一遍无所谓。
  const adj = new Map<string, Set<string>>()
  if (graph) {
    for (const e of graph.edges) {
      if (!adj.has(e.source)) adj.set(e.source, new Set())
      if (!adj.has(e.target)) adj.set(e.target, new Set())
      adj.get(e.source)!.add(e.target)
      adj.get(e.target)!.add(e.source)
    }
  }
  /** 当前聚焦的节点：悬停优先，其次是点选的那一个。 */
  const active = hover || focus
  activeRef.current = active
  const isNear = (id: string) =>
    !active || active === id || (adj.get(active)?.has(id) ?? false)
  /** 边是否与聚焦节点相连。 */
  const edgeNear = (a: string, b: string) =>
    !active || a === active || b === active

  const nodes = Array.from(nodesRef.current.values())
  // 按提及次数排序：拉远时只给排名靠前的节点画名字（门槛随缩放放宽），
  // 否则几十个名字重成一团，反而什么也读不出来。
  // 最终要画名字的节点：先按提及次数过一遍（拉远只留骨架），
  // 再在**屏幕坐标**里做一次碰撞剔除——两个名字压在一起时谁也不可读，
  // 宁可少画一个。靠前（提及多）的先占位，hover / 聚焦的那个强制保留。
  const labelIds = new Set<string>()
  const edgeLabelIds = new Set<string>()
  // 每个边标签的**最终世界坐标**（碰撞消解后的结果）。渲染层直接用它，
  // 不能重新调 edgeLabelPos——那样画出来的位置与测过的位置不一致，
  // 碰撞检测就白做了。
  const edgeLabelPositions = new Map<string, { x: number; y: number }>()
  // 引线端点：标签基线 → 线上锚点（**世界坐标**）。只在两者真的分开时才有。
  const edgeLeaderLines = new Map<string, { x1: number; y1: number; x2: number; y2: number }>()
  {
    const order = [...nodes].sort((a, b) => b.mentions - a.mentions)
    const boxes: { l: number; r: number; t: number; b: number }[] = []
    for (const n of order) {
      const forced = n.id === active
      if (!forced && !namedAt(view.k).has(n.id)) continue
      // 屏幕坐标 = 世界坐标 * k + t；文字基线下移 n.r + 12/k（世界），乘回屏幕。
      const sx = (n.x + n.r * 0) * view.k + view.tx
      const sy = (n.y + n.r + 12 / view.k) * view.k + view.ty
      const w = labelScreenWidth(n.label) * 1.08
      // 校准：字号 10 的 .ai-body 字体行框约 14px，基线上方 10、下方 4。
      // 盒高给少了，上下两个名字会互相「看不见」而叠在一起。
      const box = { l: sx - w / 2, r: sx + w / 2, t: sy - 12, b: sy + 4 }
      if (
        !forced &&
        boxes.some((b) => !(box.r < b.l || box.l > b.r || box.b < b.t || box.t > b.b))
      ) {
        continue
      }
      labelIds.add(n.id)
      boxes.push(box)
    }
    // 关系标签同理：只在放大到能看清时画，且避开已经占位的节点名。
    // 几十条「喜欢 / 关联 / 从事」压在同一片区域时，它们只是噪点。
    //
    // 这里还做一件关键的事：**把最终位置算出来存进 edgeLabelPositions**。
    // 以前是「碰撞就跳过」，于是同一对节点的几条关系只能显示一条，
    // 其余直接不画；现在改成「先试原位置 → 撞了就往法向挪 → 实在挪不开才不画」，
    // 渲染时直接用存下来的位置，保证画出来的框就是测过的框。
    if (view.k >= 0.9 && graph) {
      for (let i = 0; i < graph.edges.length; i++) {
        const e = graph.edges[i]
        const base = edgeLabelPos(e)
        if (!base) continue
        if (active && e.source !== active && e.target !== active) continue
        // 实测校准：估算宽度与实际渲染宽度之比，中文 1.009、短西文 1.05，
        // 所以乘 1.12 留安全边距。之前这里乘的是 0.95（把盒子缩小了），
        // 方向反了——碰撞检测于是认为「没撞」，字迹实际已经压在一起。
        const w = labelScreenWidth(e.label, 9.5) * 1.12
        // 候选位置：原位置，然后交替往法向上下挪 1~3 格。
        // 法向取边方向的垂直方向，换算成屏幕像素（13px 一格）。
        const a = nodesRef.current.get(e.source)!
        const b = nodesRef.current.get(e.target)!
        const dx = b.x - a.x
        const dy = b.y - a.y
        const len = Math.max(1, Math.hypot(dx, dy))
        const nx = -dy / len
        const ny = dx / len
        let picked: { l: number; r: number; t: number; b: number } | null = null
        let pickedXY: { x: number; y: number } | null = null
        // 半步也要试：只试整格时，两个标签刚好卡在半格上就永远挤在一起。
        for (const shift of [0, 1, -1, 1.5, -1.5, 2, -2, 2.5, -2.5, 3, -3, 4, -4]) {
          const wx = base.x + (nx * shift * 13) / view.k
          const wy = base.y + (ny * shift * 13) / view.k
          const mx = wx * view.k + view.tx
          const my = wy * view.k + view.ty
          // 盒高按实际渲染给：9.5px 字号的行框 14px，基线上方 11、下方 3
          // （实测 rect 的 top 在基线 -11、bottom 在基线 +3）。
          // 给少了会让上下相邻的两个标签互相「看不见」，撞了也不报。
          const box = { l: mx - w / 2, r: mx + w / 2, t: my - 11, b: my + 3 }
          if (boxes.some((x) => !(box.r < x.l || box.l > x.r || box.b < x.t || box.t > x.b))) continue
          picked = box
          pickedXY = { x: wx, y: wy }
          break
        }
        if (!picked || !pickedXY) continue
        const rk = edgeRenderKey(e)
        edgeLabelIds.add(rk)
        edgeLabelPositions.set(rk, pickedXY)
        // 引线：从标签底边中点连到线上的锚点。只有标签真的被抬离/错开时
        // 才画，否则它就是一条零长度的线（白画还多一层 DOM）。
        // 引线存**世界坐标**（渲染层在同一个 transform 组里，不用换算）。
        // 距离阈值按屏幕 3px 折成世界坐标：太短就是一条零长度线，白多一层 DOM。
        const gap = Math.hypot(pickedXY.x - base.ax, pickedXY.y - base.ay)
        if (gap * view.k > 3) {
          // 起点在标签基线往上 2px（屏幕）处，终点是线上的锚点。
          edgeLeaderLines.set(rk, {
            x1: pickedXY.x,
            y1: pickedXY.y - 2 / view.k,
            x2: base.ax,
            y2: base.ay,
          })
        }
        boxes.push(picked)
      }
    }
  }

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
  // 元素图里的 kind 与记忆 kind 是两套词汇，不能直接套 KIND_LABEL。
  const KIND_TEXT: Record<string, string> = {
    person: '人物',
    project: '项目',
    place: '地点',
    org: '组织',
    concept: '概念',
    thing: '事物',
  }

  return (
    <div>
      <div className={`graph-wrap${expanded ? ' graph-expanded' : ''}`} ref={wrapRef}>
        <div className="graph-toolbar">
          <Tooltip title="缩小（滚轮向下 / 触控板捏合 / 按 -）">
            <Button size="small" icon={<ZoomOutOutlined />} onClick={() => zoomAt(0.8)} />
          </Tooltip>
          <Tooltip title="放大（滚轮向上 / 触控板捏合 / 按 +）">
            <Button size="small" icon={<ZoomInOutlined />} onClick={() => zoomAt(1.25)} />
          </Tooltip>
          <Tooltip title="适配窗口，看全局（按 0 / 双击空白处）">
            <Button size="small" icon={<AimOutlined />} onClick={fit} />
          </Tooltip>
          <Tooltip title="1:1 原始比例（按 1）">
            <Button size="small" onClick={() => setZoom(1)}>
              1:1
            </Button>
          </Tooltip>
          {/* 滑杆是「绝对」控制：滚轮只能相对地加减，滑杆能看到自己拖到了哪一档。
              用对数刻度，因为缩放的感知本来就是乘除而不是加减。
              不套 Tooltip：拖动手柄时外层 Tooltip 会抢 pointer，时不时弹一下。 */}
          <Slider
            className="graph-zoom-slider"
            min={Math.log(0.12)}
            max={Math.log(6)}
            step={0.01}
            value={Math.log(clamp(view.k, 0.12, 6))}
            onChange={(v: number) => setZoom(Math.exp(v))}
            tooltip={{ formatter: () => `${Math.round(view.k * 100)}%` }}
          />
          <span className="graph-zoom">{Math.round(view.k * 100)}%</span>
          <Tooltip title={expanded ? '恢复原高度' : '展开成大图，够高才看得清' }>
            <Button
              size="small"
              type={expanded ? 'primary' : 'default'}
              icon={expanded ? <ShrinkOutlined /> : <ArrowsAltOutlined />}
              onClick={() => setExpanded((v) => !v)}
            />
          </Tooltip>
          {focus && (
            <>
              <Tooltip title="把当前聚焦的节点放大到中间">
                <Button size="small" onClick={() => zoomToNode(focus)}>
                  看细节
                </Button>
              </Tooltip>
              <Button size="small" type="link" onClick={() => setFocus(null)}>
                取消聚焦
              </Button>
            </>
          )}
        </div>
        <svg
          ref={svgRef}
          className="graph-svg"
          tabIndex={0}
          aria-label="关联图：滚轮或加减号缩放，按 0 适配窗口，方向键平移"
          onKeyDown={onGraphKeyDown}
          viewBox={`0 0 ${W} ${H}`}
          preserveAspectRatio="none"
          onPointerDown={onPointerDownBg}
          onPointerMove={onPointerMove}
          onPointerUp={endDrag}
          onPointerLeave={endDrag}
          onDoubleClick={() => {
            setFocus(null)
            fit()
          }}
        >
          <g transform={`translate(${view.tx} ${view.ty}) scale(${view.k})`}>
            {/* 绘制顺序就是层叠顺序，这是问题根源也是修法：
                以前每条边把自己的 line 和 text 画在同一个 <g> 里，
                后面的边一画就把前面的标签横穿、划成碎片——实测「考虑开发」
                被 16 条线穿过，其中 12 条在它之后绘制。现在分三层：
                ①所有线 → ②节点圆点 → ③所有文字（带底色描边）。 */}
            <g className="graph-edges">
              {graph.edges.map((e, i) => {
                const a = nodesRef.current.get(e.source)
                const b = nodesRef.current.get(e.target)
                if (!a || !b) return null
                const near = edgeNear(e.source, e.target)
                return (
                  <line
                    key={i}
                    x1={a.x}
                    y1={a.y}
                    x2={b.x}
                    y2={b.y}
                    stroke={active && near ? 'rgba(124,228,255,.75)' : 'rgba(77,163,255,.22)'}
                    strokeWidth={active && near ? 1.6 : 1}
                    opacity={near ? 1 : 0.12}
                    vectorEffect="non-scaling-stroke"
                  />
                )
              })}
            </g>
            {nodes.map((n) => {
              const color = KIND_COLOR[n.kind] || '#8fa0b8'
              const near = isNear(n.id)
              const isActive = active === n.id
              // 名字不在这一层画了（见下面第三层 graph-labels）：
              // 和边标签同理，文字必须在所有线之后绘制，否则会被后画的线划穿。
              return (
                <g key={n.id} opacity={near ? 1 : 0.18}>
                  <circle
                    cx={n.x}
                    cy={n.y}
                    r={n.r + (isActive ? 10 : 7)}
                    fill={color}
                    opacity={isActive ? 0.22 : 0.1}
                    style={{ pointerEvents: 'none' }}
                  />
                  <circle
                    cx={n.x}
                    cy={n.y}
                    r={n.r}
                    fill={n.isSelf ? 'url(#selfGrad)' : color}
                    fillOpacity={n.isSelf ? 1 : 0.72}
                    stroke={isActive ? '#cfe9ff' : color}
                    strokeWidth={isActive ? 2.2 : 1.4}
                    vectorEffect="non-scaling-stroke"
                    style={{ cursor: 'grab' }}
                    onPointerEnter={() => setHover(n.id)}
                    onPointerLeave={() => setHover(null)}
                    onPointerDown={(e) => {
                      e.stopPropagation()
                      dragRef.current.node = n.id
                      dragRef.current.moved = false
                      dragRef.current.px = e.clientX
                      dragRef.current.py = e.clientY
                      ;(e.target as Element).setPointerCapture?.(e.pointerId)
                    }}
                    onPointerUp={() => {
                      // 没拖动就当成「点选聚焦」：拖完松手不该意外切视角。
                      if (!dragRef.current.moved) setFocus((f) => (f === n.id ? null : n.id))
                    }}
                    onDoubleClick={(e) => {
                      // 双击节点直接把它放大到中间：比「先点穴、再点看细节」少一步。
                      e.stopPropagation()
                      setFocus(n.id)
                      zoomToNode(n.id)
                    }}
                  />
                  {/* 悬停提示：放大后一个圆点看不出是什么，这里给出全名与类型 */}
                  <title>{`${n.label} · ${KIND_TEXT[n.kind] || n.kind}`}</title>
                </g>
              )
            })}
            {/* 2.5 层：标签引线。标签被抬离了自己的线，需要一根很短的引线
                说明「这个词属于这条线」，否则用户会以为它标在相邻的边上。
                画在文字之前：引线是配角，不该压住字。 */}
            <g className="graph-leaders">
              {Array.from(edgeLeaderLines.entries()).map(([k, l]) => {
                const e = graph.edges.find((x) => edgeRenderKey(x) === k)
                if (!e) return null
                const near = edgeNear(e.source, e.target)
                if (!near) return null
                return (
                  <line
                    key={'ld' + k}
                    x1={l.x1}
                    y1={l.y1}
                    x2={l.x2}
                    y2={l.y2}
                    stroke={active && near ? 'rgba(140,190,240,.5)' : 'rgba(110,140,175,.32)'}
                    strokeWidth={1}
                    vectorEffect="non-scaling-stroke"
                    style={{ pointerEvents: 'none' }}
                  />
                )
              })}
            </g>
            {/* 第三层：所有文字。必须在所有线和节点之后，否则会被后画的线划穿。 */}
            <g className="graph-labels">
              {graph.edges.map((e, i) => {
                const key = edgeRenderKey(e)
                if (!edgeLabelIds.has(key)) return null
                const near = edgeNear(e.source, e.target)
                if (!near) return null
                // 用碰撞消解后的位置，不重算。
                const pos = edgeLabelPositions.get(key)
                if (!pos) return null
                return (
                  <text
                    key={'el' + i}
                    x={pos.x}
                    y={pos.y}
                    fill={active && near ? '#cfe0f2' : '#8194ab'}
                    fontSize={9.5 / view.k}
                    textAnchor="middle"
                    // 底衬描边：标签落在密集的线网上时，单靠颜色区分不出来，
                    // 描一圈背景色（与画布底一致的深色）把线挡在后面。
                    // 用 stroke 而不是画矩形：stroke 会跟着字形轮廓，不遮住邻居。
                    stroke="#080c12"
                    strokeWidth={3.2 / view.k}
                    paintOrder="stroke"
                    strokeLinejoin="round"
                    style={{ pointerEvents: 'none', userSelect: 'none' }}
                  >
                    {e.label}
                  </text>
                )
              })}
              {nodes.map((n) => {
                if (!labelIds.has(n.id)) return null
                const near = isNear(n.id)
                if (!near) return null
                const isActive = active === n.id
                return (
                  <text
                    key={'nl' + n.id}
                    x={n.x}
                    y={n.y + n.r + 12 / view.k}
                    fill={isActive ? '#e6f2ff' : '#a9bccf'}
                    fontSize={10 / view.k}
                    fontWeight={isActive ? 600 : 400}
                    textAnchor="middle"
                    stroke="#080c12"
                    strokeWidth={3 / view.k}
                    paintOrder="stroke"
                    strokeLinejoin="round"
                    style={{ pointerEvents: 'none', userSelect: 'none' }}
                  >
                    {visibleLabel(n.label)}
                  </text>
                )
              })}
            </g>
          </g>
          <defs>
            <radialGradient id="selfGrad">
              <stop offset="0%" stopColor="#b8e0ff" />
              <stop offset="100%" stopColor="#4da3ff" />
            </radialGradient>
          </defs>
        </svg>
      </div>
      <div style={{ marginTop: 10, fontSize: 11.5, color: 'var(--text-3)' }}>
        节点大小 = 提及次数。滚轮 / 按钮缩放、拖空白处平移、拖节点调整布局、双击空白处适配窗口；
        点击节点只保留它和直连邻居（再点一次取消）。
        <span style={{ marginLeft: 12 }}>
          {graph.nodes.length} 个实体 · {graph.edges.length} 条关系
          {focus && ' · 已聚集 1 个实体'}
        </span>
      </div>    </div>
  )
}

function clamp(v: number, lo: number, hi: number) {
  return Math.max(lo, Math.min(hi, v))
}

/**
 * 一条边所属的「节点对」键：方向无关。
 *
 * 同一对节点之间的多条关系（用户→贾维斯 有 9 条、用户→k8s 面板 有 3 条）
 * 是真实数据里最常见的情形，它们的中点完全重合，必须靠这个键分到一组
 * 再沿法向错开，否则 9 个词堆在同一个像素上。
 */
function edgeKey(e: { source: string; target: string }) {
  return e.source < e.target ? `${e.source}\u0000${e.target}` : `${e.target}\u0000${e.source}`
}

/** 一条边在渲染时的唯一键（含 label，因为同一对节点可能有多条同名关系）。 */
function edgeRenderKey(e: { source: string; target: string; label: string }) {
  return `${e.source}\u0000${e.target}\u0000${e.label}`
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
