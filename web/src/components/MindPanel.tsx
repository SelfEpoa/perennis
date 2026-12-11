import { useEffect, useMemo, useState } from 'react'
import { Button, Empty, Segmented, Spin, Tooltip } from 'antd'
import { ReloadOutlined } from '@ant-design/icons'
import { api } from '../api'
import type { MindSnapshot, MindView, PAD } from '../types'
import { pct, traitColor, fmtTime } from '../utils'
import { useElementSize } from '../useSize'

interface Props {
  view: MindView | null
  name: string
  onRefresh: () => void
}

const TRAITS: { key: keyof MindView['state']['persona']; label: string; hint: string }[] = [
  { key: 'openness', label: '开放性', hint: '对新想法的好奇与接纳程度' },
  { key: 'conscientiousness', label: '尽责性', hint: '承诺是否可靠、做事是否有条理' },
  { key: 'extraversion', label: '外向性', hint: '主动表达的倾向与情绪外露程度' },
  { key: 'agreeableness', label: '宜人性', hint: '先理解对方，还是先给判断' },
  { key: 'neuroticism', label: '神经质', hint: '情绪波动与对外部评价的敏感度' },
]

const RELS: { key: keyof MindView['state']['relationship']; label: string; hint: string }[] = [
  { key: 'trust', label: '信任', hint: '被坦诚对待、保守秘密的累积' },
  { key: 'intimacy', label: '亲密', hint: '来自自我披露的深度与情绪暴露' },
  { key: 'respect', label: '尊重', hint: '专业价值被认可的程度' },
  { key: 'familiarity', label: '熟悉', hint: '互动次数与时长，边际递减增长' },
]

export default function MindPanel({ view, name, onRefresh }: Props) {
  const [history, setHistory] = useState<MindSnapshot[]>([])
  const [loading, setLoading] = useState(false)
  const [chart, setChart] = useState<'persona' | 'relationship' | 'mood'>('relationship')

  useEffect(() => {
    loadHistory()
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [])

  async function loadHistory() {
    setLoading(true)
    try {
      const h = await api.getMindHistory()
      setHistory(h || [])
    } catch {
      /* ignore */
    } finally {
      setLoading(false)
    }
  }

  if (!view) {
    return (
      <div className="panel">
        <div className="panel-inner">
          <Empty description="加载中…" />
        </div>
      </div>
    )
  }

  const { state, baseline, tier, mood, tone } = view
  // PAD 映射到 0~100% 的坐标系
  // PAD 映到 0~100% 的坐标系；留出 6%~94% 的边，避免极值点被容器裁掉一半
  const padInset = (v: number) => 6 + v * 88
  const padX = padInset((state.mood.valence + 1) / 2)
  const padY = padInset((1 - state.mood.arousal) / 2)

  return (
    <div className="panel">
      <div className="panel-inner">
        <div className="panel-head">
          <div className="panel-title">
            {name} 的内在状态
          </div>
          <div className="panel-desc">
            这不是设定好的剧本。人格、情绪、关系都是会随对话改变的连续状态量——
            情绪会回归基线，关系会自然衰减，人格会以极慢的速度漂移。
          </div>
        </div>

        <div className="grid-4" style={{ marginBottom: 14 }}>
          <Metric label="关系阶段" value={tier} sub={`第 ${state.turns} 轮对话`} />
          <Metric label="当前情绪" value={mood} sub={moodHint(state.mood)} />
          <Metric
            label="人格稳定度"
            value={pct(1 - state.persona.neuroticism)}
            sub="越低越易被激怒"
          />
          <Metric
            label="基线愉悦"
            value={baseline.valence >= 0 ? '+' + baseline.valence.toFixed(2) : baseline.valence.toFixed(2)}
            sub="情绪回归的锚点"
          />
        </div>

        <div className="grid-2">
          <div className="card">
            <div className="card-title">大五人格 <span style={{ color: 'var(--text-3)', fontWeight: 400, fontSize: 11 }}>OCEAN</span></div>
            {TRAITS.map((t) => {
              const v = state.persona[t.key]
              return (
                <Tooltip key={t.key} title={t.hint} placement="right">
                  <div className="trait-row" style={{ cursor: 'help' }}>
                    <span className="trait-name">{t.label}</span>
                    <div className="trait-bar">
                      <div
                        className="trait-fill"
                        style={{ width: `${v * 100}%`, background: traitColor(v) }}
                      />
                    </div>
                    <span className="trait-val">{pct(v)}</span>
                  </div>
                </Tooltip>
              )
            })}
            <div style={{ fontSize: 11.5, color: 'var(--text-3)', marginTop: 12, lineHeight: 1.7 }}>
              人格每轮最多漂移 0.3%，需要长期交互才会显现。它记录的是「这段关系把我变成了什么样」。
            </div>
          </div>

          <div className="card">
            <div className="card-title">关系向量</div>
            {RELS.map((r) => {
              const v = state.relationship[r.key]
              return (
                <Tooltip key={r.key} title={r.hint} placement="right">
                  <div className="trait-row" style={{ cursor: 'help' }}>
                    <span className="trait-name">{r.label}</span>
                    <div className="trait-bar">
                      <div
                        className="trait-fill"
                        style={{
                          width: `${v * 100}%`,
                          background:
                            'linear-gradient(90deg,#3ddad7,#4da3ff)',
                        }}
                      />
                    </div>
                    <span className="trait-val">{pct(v)}</span>
                  </div>
                </Tooltip>
              )
            })}
            <div style={{ fontSize: 11.5, color: 'var(--text-3)', marginTop: 12, lineHeight: 1.7 }}>
              关系达到「信任」以上，{name} 才会主动提起你过去说过的事。
            </div>
          </div>
        </div>

        <div className="card" style={{ marginTop: 14 }}>
          <div className="card-title">
            PAD 情绪坐标
            <span style={{ color: 'var(--text-3)', fontWeight: 400, fontSize: 11 }}>
              Mehrabian 三维情感模型
            </span>
          </div>
          <div className="grid-2" style={{ alignItems: 'center' }}>
            <div className="pad-viz">
              <div className="pad-grid" />
              <div
                className="pad-dot"
                style={{ left: `${padX}%`, top: `${padY}%` }}
              />
              <span className="pad-axis" style={{ left: 12, top: 12 }}>激动 ↑</span>
              <span className="pad-axis" style={{ right: 12, bottom: 12 }}>愉悦 →</span>
            </div>
            <div>
              <MoodBar label="愉悦 valence" v={state.mood.valence} baseline={baseline.valence} />
              <MoodBar label="唤醒 arousal" v={state.mood.arousal} baseline={baseline.arousal} />
              <MoodBar label="掌控 dominance" v={state.mood.dominance} baseline={baseline.dominance} />
              <div
                style={{
                  marginTop: 14,
                  padding: '10px 12px',
                  borderRadius: 8,
                  background: 'rgba(77,163,255,.06)',
                  border: '1px solid rgba(77,163,255,.18)',
                  fontSize: 12,
                  lineHeight: 1.75,
                  color: 'var(--text-2)',
                }}
              >
                表达基调：{tone || '—'}
              </div>
            </div>
          </div>
        </div>

        <div className="card" style={{ marginTop: 14 }}>
          <div
            className="card-title"
            style={{ justifyContent: 'space-between', display: 'flex' }}
          >
            <span>演化轨迹</span>
            <span style={{ display: 'flex', gap: 8, alignItems: 'center' }}>
              <Segmented
                size="small"
                value={chart}
                onChange={(v) => setChart(v as typeof chart)}
                options={[
                  { label: '关系', value: 'relationship' },
                  { label: '人格', value: 'persona' },
                  { label: '情绪', value: 'mood' },
                ]}
                style={{ fontSize: 11 }}
              />
              <Tooltip title="刷新">
                <Button
                  size="small"
                  type="text"
                  icon={<ReloadOutlined />}
                  onClick={() => {
                    loadHistory()
                    onRefresh()
                  }}
                  style={{ color: 'var(--text-2)' }}
                />
              </Tooltip>
            </span>
          </div>
          {loading ? (
            <div style={{ padding: 40, textAlign: 'center' }}>
              <Spin />
            </div>
          ) : history.length < 2 ? (
            <div style={{ padding: 30, textAlign: 'center', color: 'var(--text-3)', fontSize: 12.5 }}>
              每天会生成一个快照。多聊几天，这里就会长出曲线。
            </div>
          ) : (
            <LineChart data={history} mode={chart} />
          )}
        </div>

        <div className="card" style={{ marginTop: 14 }}>
          <div className="card-title">人格基底</div>
          <div style={{ fontSize: 13, lineHeight: 1.85, color: 'var(--text-2)', whiteSpace: 'pre-wrap' }}>
            {view.persona}
          </div>
          <div style={{ marginTop: 12, fontSize: 11.5, color: 'var(--text-3)' }}>
            最后更新：{fmtTime(state.updated)}
          </div>
        </div>
      </div>
    </div>
  )
}

function Metric({ label, value, sub }: { label: string; value: string; sub?: string }) {
  return (
    <div className="metric">
      <div className="metric-label">{label}</div>
      <div className="metric-value" style={{ fontSize: 19 }}>
        {value}
      </div>
      {sub && <div className="metric-sub">{sub}</div>}
    </div>
  )
}

function MoodBar({ label, v, baseline }: { label: string; v: number; baseline: number }) {
  const pos = ((v + 1) / 2) * 100
  const basePos = ((baseline + 1) / 2) * 100
  return (
    <div style={{ marginBottom: 13 }}>
      <div
        style={{
          display: 'flex',
          justifyContent: 'space-between',
          fontSize: 11.5,
          color: 'var(--text-3)',
          marginBottom: 5,
        }}
      >
        <span>{label}</span>
        <span style={{ fontVariantNumeric: 'tabular-nums' }}>
          {v >= 0 ? '+' : ''}
          {v.toFixed(2)}
        </span>
      </div>
      <div
        style={{
          height: 5,
          borderRadius: 3,
          background: 'var(--bg-3)',
          position: 'relative',
        }}
      >
        <div
          style={{
            position: 'absolute',
            left: `${Math.min(pos, basePos)}%`,
            width: `${Math.abs(pos - basePos)}%`,
            top: 0,
            bottom: 0,
            background: 'linear-gradient(90deg,rgba(77,163,255,.55),#7c5cff)',
            borderRadius: 3,
          }}
        />
        <div
          style={{
            position: 'absolute',
            left: `${basePos}%`,
            top: -3,
            bottom: -3,
            width: 1,
            background: 'rgba(255,255,255,.35)',
          }}
          title="人格基线"
        />
      </div>
    </div>
  )
}

/** 轻量 SVG 折线图：不引第三方图表库，保持产物小。 */
function LineChart({
  data,
  mode,
}: {
  data: MindSnapshot[]
  mode: 'persona' | 'relationship' | 'mood'
}) {
  // 图表宽度跟着容器走，字体才不会被 SVG 一起缩放得看不清
  const { ref: wrapRef, size } = useElementSize<HTMLDivElement>({ w: 820, h: 220 })
  const series = useMemo(() => {
    if (mode === 'relationship') {
      return [
        { key: 'trust', label: '信任', color: '#4da3ff' },
        { key: 'intimacy', label: '亲密', color: '#7c5cff' },
        { key: 'respect', label: '尊重', color: '#3ddad7' },
        { key: 'familiarity', label: '熟悉', color: '#35d07f' },
      ]
    }
    if (mode === 'persona') {
      return [
        { key: 'persona.openness', label: '开放', color: '#4da3ff' },
        { key: 'persona.conscientiousness', label: '尽责', color: '#7c5cff' },
        { key: 'persona.extraversion', label: '外向', color: '#3ddad7' },
        { key: 'persona.agreeableness', label: '宜人', color: '#35d07f' },
        { key: 'persona.neuroticism', label: '神经质', color: '#ff6b81' },
      ]
    }
    return [
      { key: 'mood.valence', label: '愉悦', color: '#4da3ff' },
      { key: 'mood.arousal', label: '唤醒', color: '#ffb454' },
      { key: 'mood.dominance', label: '掌控', color: '#3ddad7' },
    ]
  }, [mode])

  const W = size.w
  // 高度固定：宽度由容器决定，字体不会被缩放
  const H = 220
  const PAD = { l: W < 420 ? 28 : 34, r: 12, t: 12, b: 24 }
  const fs = W < 420 ? 10 : 11

  const pick = (s: MindSnapshot, key: string): number => {
    const parts = key.split('.')
    let cur: any = s.state
    for (const p of parts) cur = cur?.[p]
    const n = Number(cur)
    return Number.isFinite(n) ? n : 0
  }

  // 关系是 0~1，人格 0~1，情绪 -1~1
  const yMin = mode === 'mood' ? -1 : 0
  const yMax = 1
  const n = data.length

  const x = (i: number) => PAD.l + (i / Math.max(1, n - 1)) * (W - PAD.l - PAD.r)
  const y = (v: number) => PAD.t + (1 - (v - yMin) / (yMax - yMin)) * (H - PAD.t - PAD.b)

  return (
    <div ref={wrapRef}>
      <svg viewBox={`0 0 ${W} ${H}`} style={{ width: '100%', height: 'auto', display: 'block' }}>
        {/* 网格 */}
        {[0, 0.25, 0.5, 0.75, 1].map((g) => {
          const val = yMin + g * (yMax - yMin)
          return (
            <g key={g}>
              <line
                x1={PAD.l}
                x2={W - PAD.r}
                y1={y(val)}
                y2={y(val)}
                stroke="#1e2836"
                strokeWidth={1}
              />
              <text x={4} y={y(val) + 3} fill="#5c6b80" fontSize={fs - 1}>
                {val.toFixed(1)}
              </text>
            </g>
          )
        })}
        {series.map((s) => {
          const pts = data.map((d, i) => `${x(i)},${y(pick(d, s.key))}`).join(' ')
          return (
            <polyline
              key={s.key}
              points={pts}
              fill="none"
              stroke={s.color}
              strokeWidth={1.7}
              strokeLinejoin="round"
              strokeLinecap="round"
            />
          )
        })}
        {/* 首尾日期 */}
        <text x={PAD.l} y={H - 6} fill="#5c6b80" fontSize={fs - 1}>
          {data[0]?.day}
        </text>
        <text x={W - PAD.r} y={H - 6} fill="#5c6b80" fontSize={fs - 1} textAnchor="end">
          {data[n - 1]?.day}
        </text>
      </svg>
      <div style={{ display: 'flex', gap: 16, flexWrap: 'wrap', marginTop: 8, paddingLeft: 4 }}>
        {series.map((s) => (
          <span
            key={s.key}
            style={{ display: 'flex', alignItems: 'center', gap: 6, fontSize: 11.5, color: '#8fa0b8' }}
          >
            <span style={{ width: 14, height: 2, background: s.color, borderRadius: 1 }} />
            {s.label}
          </span>
        ))}
      </div>
    </div>
  )
}

function moodHint(m: PAD): string {
  if (m.valence > 0.4 && m.arousal > 0.3) return '心情好，话会多一点'
  if (m.valence < -0.3) return '偏低落，会更克制'
  if (m.arousal > 0.5) return '被激活，反应更快'
  if (m.arousal < -0.3) return '很放松，句子更长'
  return '平稳'
}
