import dayjs from 'dayjs'
import relativeTime from 'dayjs/plugin/relativeTime'
import 'dayjs/locale/zh-cn'

dayjs.extend(relativeTime)
dayjs.locale('zh-cn')

export function relTime(unix?: number): string {
  if (!unix) return '—'
  return dayjs.unix(unix).fromNow()
}

export function fmtTime(unix?: number): string {
  if (!unix) return '—'
  const d = dayjs.unix(unix)
  const now = dayjs()
  if (d.isSame(now, 'day')) return d.format('HH:mm')
  if (d.isSame(now, 'year')) return d.format('M月D日 HH:mm')
  return d.format('YYYY年M月D日')
}

export function pct(v: number): string {
  return `${Math.round((v || 0) * 100)}%`
}

export const KIND_LABEL: Record<string, string> = {
  episodic: '情景',
  semantic: '事实',
  procedural: '方法',
  reflection: '洞察',
  identity: '自我',
  goal: '目标',
}

export const STAGE_LABEL: Record<string, string> = {
  appraisal: '体会',
  recall: '回想',
  emotion: '情绪',
  tool: '工具',
  memory: '记忆',
  consolidate: '整理',
  plan: '计划',
  reflect: '反思',
  reasoning: '推理',
  done: '完成',
  error: '异常',
}

export function traitColor(v: number): string {
  if (v > 0.7) return 'linear-gradient(90deg,#4da3ff,#7c5cff)'
  if (v > 0.4) return 'linear-gradient(90deg,#3ddad7,#4da3ff)'
  return 'linear-gradient(90deg,#5c6b80,#3ddad7)'
}
