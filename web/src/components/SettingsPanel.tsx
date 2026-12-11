import { useEffect, useState } from 'react'
import { Button, Form, Input, InputNumber, Select, Slider, Switch, message, Alert, Divider } from 'antd'
import { ApiOutlined, SaveOutlined, CheckCircleFilled, CloseCircleFilled } from '@ant-design/icons'
import { api } from '../api'
import type { ConfigView } from '../types'

interface Props {
  config: ConfigView | null
  onSaved: () => void
}

const PRESETS = [
  {
    label: 'OpenAI',
    protocol: 'openai',
    base_url: 'https://api.openai.com/v1',
    model: 'gpt-4o',
  },
  {
    label: 'DeepSeek',
    protocol: 'openai',
    base_url: 'https://api.deepseek.com/v1',
    model: 'deepseek-chat',
  },
  {
    label: 'Anthropic Claude',
    protocol: 'anthropic',
    base_url: 'https://api.anthropic.com',
    model: 'claude-sonnet-4-20250514',
  },
  {
    label: '月之暗面 Kimi',
    protocol: 'openai',
    base_url: 'https://api.moonshot.cn/v1',
    model: 'moonshot-v1-8k',
  },
  {
    label: '阿里通义',
    protocol: 'openai',
    base_url: 'https://dashscope.aliyuncs.com/compatible-mode/v1',
    model: 'qwen-plus',
  },
  {
    label: '本地 Ollama',
    protocol: 'openai',
    base_url: 'http://127.0.0.1:11434/v1',
    model: 'qwen2.5:14b',
  },
  {
    label: '本地 vLLM / OneAPI',
    protocol: 'openai',
    base_url: 'http://127.0.0.1:8000/v1',
    model: 'your-model',
  },
]

export default function SettingsPanel({ config, onSaved }: Props) {
  const [form] = Form.useForm()
  const [saving, setSaving] = useState(false)
  const [testing, setTesting] = useState(false)
  const [testResult, setTestResult] = useState<{ ok: boolean; msg: string } | null>(null)

  useEffect(() => {
    if (config) {
      form.setFieldsValue({
        protocol: config.protocol,
        base_url: config.base_url,
        model: config.model,
        api_key: '',
        temperature: config.temperature,
        max_tokens: config.max_tokens,
        name: config.name,
        persona: config.persona,
        proactive_enabled: config.proactive_enabled,
        proactive_idle_minutes: config.proactive_idle_minutes,
      })
    }
  }, [config, form])

  async function save() {
    const v = await form.validateFields()
    setSaving(true)
    try {
      const patch: Record<string, unknown> = { ...v }
      if (!v.api_key) delete patch.api_key
      await api.putConfig(patch)
      message.success('已保存，新配置立即生效')
      onSaved()
    } catch (e) {
      message.error(String(e))
    } finally {
      setSaving(false)
    }
  }

  async function test() {
    setTesting(true)
    setTestResult(null)
    try {
      const r = await api.testConfig()
      if (r.ok) {
        setTestResult({ ok: true, msg: `连接成功 · ${r.model} · ${r.elapsed} · 回复「${r.reply}」` })
      } else {
        setTestResult({ ok: false, msg: r.error || '连接失败' })
      }
    } catch (e) {
      setTestResult({ ok: false, msg: String(e) })
    } finally {
      setTesting(false)
    }
  }

  function applyPreset(p: (typeof PRESETS)[number]) {
    form.setFieldsValue({ protocol: p.protocol, base_url: p.base_url, model: p.model })
  }

  return (
    <div className="panel">
      <div className="panel-inner">
        <div className="panel-head">
          <div className="panel-title">设置</div>
          <div className="panel-desc">
            支持任何 OpenAI 兼容协议（/chat/completions）或 Anthropic Messages 协议的服务。
            配置保存在本地 <code style={{ color: '#7fd1ff' }}>config.local.yaml</code>，不会上传到任何地方。
          </div>
        </div>

        {!config?.has_key && (
          <Alert
            type="warning"
            showIcon
            message="还没有配置 API Key"
            description="填好下面两项，贾维斯才能开始说话：模型服务地址 + API Key。"
            style={{ marginBottom: 16 }}
          />
        )}

        <div className="card">
          <div className="card-title">模型服务</div>

          <div style={{ display: 'flex', gap: 8, flexWrap: 'wrap', marginBottom: 18 }}>
            {PRESETS.map((p) => (
              <Button key={p.label} size="small" onClick={() => applyPreset(p)}>
                {p.label}
              </Button>
            ))}
          </div>

          <Form form={form} layout="vertical">
            <div className="grid-2">
              <Form.Item name="protocol" label="协议" rules={[{ required: true }]}>
                <Select
                  options={[
                    { value: 'openai', label: 'OpenAI 兼容 (/chat/completions)' },
                    { value: 'anthropic', label: 'Anthropic (/v1/messages)' },
                  ]}
                />
              </Form.Item>
              <Form.Item
                name="model"
                label="模型名"
                rules={[{ required: true, message: '请填写模型名' }]}
                extra="例如 gpt-4o / deepseek-chat / claude-sonnet-4-20250514"
              >
                <Input placeholder="gpt-4o-mini" />
              </Form.Item>
            </div>

            <Form.Item
              name="base_url"
              label="服务地址"
              rules={[{ required: true, message: '请填写服务地址' }]}
              extra="OpenAI 协议填到 /v1 为止；Anthropic 填到域名即可（会自动补 /v1/messages）"
            >
              <Input placeholder="https://api.openai.com/v1" />
            </Form.Item>

            <Form.Item
              name="api_key"
              label="API Key"
              extra={
                config?.has_key
                  ? `当前已配置：${config.key_hint}（留空则保持不变）`
                  : '填入后立刻可用'
              }
            >
              <Input.Password placeholder={config?.has_key ? '留空保持不变' : 'sk-...'} />
            </Form.Item>

            <div className="grid-2">
              <Form.Item name="temperature" label="温度（越高越有性格）">
                <Slider min={0} max={1.5} step={0.05} marks={{ 0: '严谨', 0.85: '默认', 1.5: '放飞' }} />
              </Form.Item>
              <Form.Item name="max_tokens" label="单次最大输出 token">
                <InputNumber min={256} max={32000} step={256} style={{ width: '100%' }} />
              </Form.Item>
            </div>

            <div style={{ display: 'flex', gap: 10, alignItems: 'center', marginTop: 4 }}>
              <Button type="primary" icon={<SaveOutlined />} onClick={save} loading={saving}>
                保存配置
              </Button>
              <Button icon={<ApiOutlined />} onClick={test} loading={testing}>
                测试连接
              </Button>
              {testResult && (
                <span
                  style={{
                    fontSize: 12,
                    color: testResult.ok ? 'var(--green)' : 'var(--rose)',
                    display: 'flex',
                    alignItems: 'center',
                    gap: 6,
                    minWidth: 0,
                  }}
                >
                  {testResult.ok ? <CheckCircleFilled /> : <CloseCircleFilled />}
                  <span style={{ wordBreak: 'break-all' }}>{testResult.msg}</span>
                </span>
              )}
            </div>
          </Form>
        </div>

        <Divider style={{ borderColor: 'var(--line)', margin: '22px 0 18px' }} />

        <div className="card">
          <div className="card-title">人格与主动性</div>
          <Form form={form} layout="vertical">
            <Form.Item name="name" label="名字">
              <Input placeholder="贾维斯" />
            </Form.Item>
            <Form.Item
              name="persona"
              label="人格基底"
              extra="这是人格的起点。之后它会根据你们的交互慢慢漂移——你可以在「内在」面板看到变化。"
            >
              <Input.TextArea rows={5} />
            </Form.Item>
            <div className="grid-2">
              <Form.Item
                name="proactive_enabled"
                label="允许主动开口"
                valuePropName="checked"
                extra="在你长时间沉默后，它会像人一样主动找你说话"
              >
                <Switch />
              </Form.Item>
              <Form.Item
                name="proactive_idle_minutes"
                label="静默多久后考虑主动（分钟）"
                extra="还会受到每日配额与冷却时间的约束，不会刷屏"
              >
                <InputNumber min={30} max={2880} step={30} style={{ width: '100%' }} />
              </Form.Item>
            </div>
            <Button type="primary" icon={<SaveOutlined />} onClick={save} loading={saving}>
              保存
            </Button>
          </Form>
        </div>

        <div className="card" style={{ marginTop: 14 }}>
          <div className="card-title">数据</div>
          <div style={{ fontSize: 12.5, color: 'var(--text-2)', lineHeight: 1.9 }}>
            数据目录：<code style={{ color: '#7fd1ff' }}>{config?.data_dir}</code>
            <br />
            所有对话、记忆、人格状态都存在本地的 SQLite 里（jarvis.db），完全离线可控。
            <br />
            你也可以在「记忆」面板导出/导入记忆（JSON）。
          </div>
        </div>
      </div>
    </div>
  )
}
