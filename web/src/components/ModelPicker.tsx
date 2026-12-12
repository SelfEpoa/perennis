import { useCallback, useEffect, useMemo, useRef, useState } from 'react'
import { AutoComplete, Button, Input, Space, Tag, Tooltip, message } from 'antd'
import { ReloadOutlined, CloudDownloadOutlined } from '@ant-design/icons'
import { api } from '../api'
import type { ModelInfo } from '../types'

interface Props {
  /** 当前值（表单受控）。 */
  value?: string
  onChange?: (v: string) => void
  /** 用哪一套端点去拉列表。 */
  target: 'chat' | 'fast'
  /** 未保存的临时覆盖，让用户改完地址先试再存。 */
  baseURL?: string
  protocol?: string
  placeholder?: string
  /** 后端是否已有 Key；没有就不自动拉，避免一进设置就报错。 */
  hasKey?: boolean
}

/**
 * 模型选择器：输入即模糊匹配，下拉里是供应商的**真实**模型列表。
 *
 * 为什么不用普通 Select：云端模型几十上百个，用户记不住全名，
 * 而且很多网关的模型名是长前缀（claude-sonnet-4-20250514）。
 * AutoComplete + 后端 FilterModels 做「前缀 > 子串 > 顺序包含」三级匹配，
 * 输入 son4 也能命中。
 *
 * 列表是现拉的，不缓存：模型上下架很频繁，缓存下来反而会选到已下线的模型。
 * 拉失败（网关不提供 /v1/models）时降级成纯手填，不阻塞保存。
 */
export default function ModelPicker({
  value,
  onChange,
  target,
  baseURL,
  protocol,
  placeholder,
  hasKey,
}: Props) {
  const [models, setModels] = useState<ModelInfo[]>([])
  const [loading, setLoading] = useState(false)
  const [error, setError] = useState('')
  const [endpoint, setEndpoint] = useState('')
  const [fetched, setFetched] = useState(false)
  // 输入框里的文字（AutoComplete 自己也会管，但我们需要它做本地过滤）。
  const [text, setText] = useState(value || '')
  const lastKey = useRef('')

  useEffect(() => {
    setText(value || '')
  }, [value])

  const load = useCallback(
    async (silent = false) => {
      if (!hasKey && !silent) return
      setLoading(true)
      setError('')
      try {
        const r = await api.listModels({ target, base_url: baseURL, protocol })
        setModels(r.models || [])
        setEndpoint(r.endpoint || '')
        setError(r.error || '')
        setFetched(true)
        if (r.error && !silent) message.warning(`没拉到模型列表：${r.error}`)
      } catch (e) {
        setError(String(e))
      } finally {
        setLoading(false)
      }
    },
    // baseURL/protocol 变化要能触发重新拉取，所以进依赖。
    [target, baseURL, protocol, hasKey],
  )

  // 首次进入：有 Key 就自动拉一次，省得用户还得先点一下。
  useEffect(() => {
    const k = `${target}|${baseURL}|${protocol}`
    if (hasKey && k !== lastKey.current) {
      lastKey.current = k
      void load(true)
    }
  }, [hasKey, target, baseURL, protocol, load])

  const options = useMemo(() => {
    const q = text.trim().toLowerCase()
    const list = q
      ? models.filter((m) => {
          const id = m.id.toLowerCase()
          const name = (m.display_name || '').toLowerCase()
          return id.includes(q) || name.includes(q) || subseq(q, id)
        })
      : models
    return list.slice(0, 200).map((m) => ({
      value: m.id,
      label: (
        <span style={{ display: 'flex', alignItems: 'center', gap: 8 }}>
          <span style={{ fontFamily: 'ui-monospace, monospace', fontSize: 12.5 }}>{m.id}</span>
          {m.display_name && m.display_name !== m.id && (
            <span style={{ color: 'var(--text-3)', fontSize: 11 }}>{m.display_name}</span>
          )}
        </span>
      ),
    }))
  }, [models, text])

  return (
    <Space.Compact style={{ width: '100%' }}>
      <AutoComplete
        value={text}
        options={options}
        style={{ width: '100%' }}
        placeholder={placeholder || '输入模型名，或点右边拉取供应商列表'}
        onChange={(v) => {
          setText(v)
          onChange?.(v)
        }}
        onSelect={(v) => {
          setText(String(v))
          onChange?.(String(v))
        }}
        // 允许自由输入：网关可能有不走 /v1/models 的私有模型名。
        onBlur={() => onChange?.(text)}
        filterOption={false}
        notFoundContent={
          loading ? '正在向供应商拉取…' : fetched ? '没有匹配的模型（仍可直接手填）' : null
        }
      />
      <Tooltip
        title={
          error
            ? `拉取失败：${error}`
            : endpoint
              ? `来源：${endpoint}（${models.length} 个模型）`
              : '向供应商拉取可用模型列表'
        }
      >
        <Button
          icon={fetched ? <ReloadOutlined /> : <CloudDownloadOutlined />}
          loading={loading}
          onClick={() => void load()}
        />
      </Tooltip>
    </Space.Compact>
  )
}

/** 顺序包含：q 的字符按序出现在 s 里即可（son4 → claude-sonnet-4）。 */
function subseq(q: string, s: string): boolean {
  let i = 0
  for (const ch of s) {
    if (i < q.length && q[i] === ch) {
      i++
      if (i === q.length) return true
    }
  }
  return false
}

/** 模型名旁边的小标签：让用户一眼看出这是手填的还是拉下来的。 */
export function ModelOriginTag({ count }: { count: number }) {
  if (!count) return null
  return <Tag style={{ marginLeft: 8, fontSize: 11 }}>可拉取 {count}</Tag>
}
