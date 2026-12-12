import { useEffect, useState } from 'react'
import {
  Button,
  Form,
  Input,
  InputNumber,
  Select,
  Slider,
  Switch,
  message,
  Alert,
  Divider,
  Checkbox,
  Tooltip,
  Tag,
} from 'antd'
import {
  ApiOutlined,
  SaveOutlined,
  CheckCircleFilled,
  CloseCircleFilled,
  ThunderboltOutlined,
  ReloadOutlined,
  CodeOutlined,
  PictureOutlined,
} from '@ant-design/icons'
import { api } from '../api'
import type { ConfigView } from '../types'
import ModelPicker from './ModelPicker'

interface Props {
  config: ConfigView | null
  onSaved: () => void
}

// 推理强度的兜底选项：正常情况下列表由后端 /api/config 的
// reasoning_by_protocol 按协议下发，这样两边协议的真实级别一变（新增 xhigh、max），
// 前端不用改代码。这里只用于后端还没返回该字段的旧版本。
const FALLBACK_OPENAI_LEVELS: { value: string; label: string }[] = [
  { value: '', label: '关闭（不发 reasoning_effort）' },
  { value: 'none', label: 'none · 不思考' },
  { value: 'minimal', label: 'minimal · 最少思考' },
  { value: 'low', label: 'low · 低' },
  { value: 'medium', label: 'medium · 中' },
  { value: 'high', label: 'high · 高' },
  { value: 'xhigh', label: 'xhigh · 超高' },
  { value: 'max', label: 'max · 最高' },
]

const FALLBACK_ANTHROPIC_LEVELS: { value: string; label: string }[] = [
  { value: '', label: '关闭（不发 thinking）' },
  { value: 'minimal', label: 'minimal · 预算 1k' },
  { value: 'low', label: 'low · 预算 2k' },
  { value: 'medium', label: 'medium · 预算 4k' },
  { value: 'high', label: 'high · 预算 8k' },
  { value: 'xhigh', label: 'xhigh · 预算 16k' },
  { value: 'max', label: 'max · 预算 32k' },
]

const FALLBACK_THINKING_MODES = [
  { value: 'enabled', label: 'enabled · 固定预算思考' },
  { value: 'adaptive', label: 'adaptive · 由模型自己决定' },
  { value: 'disabled', label: 'disabled · 显式关闭' },
]

const FALLBACK_EFFORTS = [
  { value: '', label: '不指定（模型默认）' },
  { value: 'low', label: 'low · 轻度' },
  { value: 'medium', label: 'medium · 中等' },
  { value: 'high', label: 'high · 深度' },
  { value: 'xhigh', label: 'xhigh · 超深度' },
  { value: 'max', label: 'max · 最大' },
]


// ReasoningFields 渲染一个端点自己的推理控件。
//
// prefix 为空 = 主模型（reasoning_effort / thinking_mode / thinking_budget / anthropic_effort）；
// prefix 为 "fast_" = 辅助模型。两边**绝不共用同一个名字**：它们往往是不同的模型，
// 把它们挤成一个“推理级别”只会把一个端点的配置发给另一个端点。
type ReasoningFieldsProps = {
  prefix: string
  isAnthropic: boolean
  levels: { value: string; label: string }[]
  thinkingModes: { value: string; label: string }[]
  efforts: { value: string; label: string }[]
}

function ReasoningFields({ prefix, isAnthropic, levels, thinkingModes, efforts }: ReasoningFieldsProps) {
  if (!isAnthropic) {
    return (
      <Form.Item
        name={prefix + 'reasoning_effort'}
        label={
          <span>
            <ThunderboltOutlined style={{ marginRight: 6 }} />
            推理级别
          </span>
        }
        extra="原样发送 reasoning_effort。关闭时不发该字段，最省 token；不支持推理的模型请保持关闭，否则会 400。"
      >
        <Select options={levels.map((l) => ({ value: l.value, label: l.label }))} placeholder="关闭" />
      </Form.Item>
    )
  }
  return (
    <>
      {/* Anthropic 也有「级别」，只是它的作用是**总档位**：
          下面三个旋钮留空时，模式 / 预算 / 深度都从这一档推导出来。
          不摆出来就只能去猜「预算填多少才等于 high」，所以它必须可设。 */}
      <Form.Item
        name={prefix + 'reasoning_effort'}
        label={
          <span>
            <ThunderboltOutlined style={{ marginRight: 6 }} />
            推理级别（总档位）
          </span>
        }
        extra="下面三个旋钮留空时，思考模式 / 预算 / 深度都按这一档推导；填了就以下面为准。关闭 = 完全不思考。"
      >
        <Select options={levels.map((l) => ({ value: l.value, label: l.label }))} placeholder="关闭" />
      </Form.Item>
      <div className="grid-2">
        <Form.Item
          name={prefix + 'thinking_mode'}
          label="思考模式（thinking.type）"
          extra="enabled 走固定预算；adaptive 由模型自己决定；disabled 显式关闭"
        >
          <Select
            allowClear
            options={thinkingModes.map((m) => ({ value: m.value, label: m.label }))}
            placeholder="enabled"
          />
        </Form.Item>
        <Form.Item
          name={prefix + 'anthropic_effort'}
          label="思考深度（output_config.effort）"
          extra="与预算无关的另一个旋钮：决定「肯想多深」。留空 = 模型默认"
        >
          <Select
            allowClear
            options={efforts.map((m) => ({ value: m.value, label: m.label }))}
            placeholder="不指定（模型默认）"
          />
        </Form.Item>
      </div>
      <Form.Item
        name={prefix + 'thinking_budget'}
        label="思考预算（budget_tokens）"
        extra="只对 enabled 有意义：必须 ≥1024 且小于单次最大输出 token。留空则按推理级别推导。"
      >
        <InputNumber
          min={1024}
          max={128000}
          step={1024}
          style={{ width: '100%' }}
          placeholder="按推理级别推导"
        />
      </Form.Item>
    </>
  )
}

// ModalitiesField 是一个端点支持的输入模态。主模型与辅助模型各一份。
function ModalitiesField({ name, extra }: { name: string; extra: string }) {
  return (
    <Form.Item
      name={name}
      label={
        <span>
          <PictureOutlined style={{ marginRight: 6 }} />
          模型支持的模态
        </span>
      }
      extra={extra}
    >
      <Checkbox.Group
        options={[
          { value: 'text', label: '文本' },
          { value: 'image', label: '图片' },
          { value: 'audio', label: '音频' },
          { value: 'video', label: '视频' },
        ]}
      />
    </Form.Item>
  )
}

export default function SettingsPanel({ config, onSaved }: Props) {
  const [form] = Form.useForm()
  const [saving, setSaving] = useState(false)
  const [testing, setTesting] = useState(false)
  const [testingFast, setTestingFast] = useState(false)
  const [fastResult, setFastResult] = useState<{ ok: boolean; msg: string } | null>(null)
  const [testResult, setTestResult] = useState<{ ok: boolean; msg: string } | null>(null)
  // 推理由协议决定形状：OpenAI 只有「级别」，Anthropic 才有「模式 + 预算 + effort」。
  // 用 Form.useWatch 而不是 useState 读：用户把协议下拉切走时，
  // 控件形状必须立刻跟着变，等到保存再变就晚了。
  const protocol = Form.useWatch('protocol', form) || config?.protocol || 'openai'
  const isAnthropic = protocol === 'anthropic'
  // 辅助模型是否跟随主模型。默认跟随，展开后才出现独立的协议/地址/Key。
  const followFast = Form.useWatch('fast_follow_chat', form) ?? config?.fast_follow_chat ?? true
  const group = config?.reasoning_by_protocol?.[protocol]
  const levels =
    group?.levels?.length
      ? group.levels
      : isAnthropic
        ? FALLBACK_ANTHROPIC_LEVELS
        : FALLBACK_OPENAI_LEVELS
  const thinkingModes = config?.thinking_modes?.length ? config.thinking_modes : FALLBACK_THINKING_MODES
  const efforts = config?.efforts?.length ? config.efforts : FALLBACK_EFFORTS
  // 辅助端点可能是另一家协议，所以它自己的推理控件形状也要单独算。
  const fastProtocol = Form.useWatch('fast_protocol', form) || config?.fast_protocol || 'openai'
  const fastIsAnthropic = fastProtocol === 'anthropic'
  const fastGroup = config?.reasoning_by_protocol?.[fastProtocol]
  const fastLevels =
    fastGroup?.levels?.length
      ? fastGroup.levels
      : fastIsAnthropic
        ? FALLBACK_ANTHROPIC_LEVELS
        : FALLBACK_OPENAI_LEVELS

  // 实际生效的 shell 名字：配置的是 id，界面要显示人能认的 label。
  const effectiveShellLabel =
    (config?.shells ?? []).find((s) => s.id === config?.tool_shell_effective)?.label ||
    config?.tool_shell_effective ||
    '自动'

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
        // 后端用空字符串表示「关闭」，这里保持一致，不要用 'off' 这个不存在的值。
        reasoning_effort: config.reasoning_effort ?? '',
        thinking_mode: config.thinking_mode ?? '',
        thinking_budget: config.thinking_budget || undefined,
        anthropic_effort: config.anthropic_effort ?? '',
        max_retries: config.max_retries ?? 0,
        retry_interval_ms: config.retry_interval_ms ?? 0,
        max_rounds: config.max_rounds ?? 8,
        modalities: config.modalities?.length ? config.modalities : ['text'],
        enable_bash: config.enable_bash,
        tool_shell: config.tool_shell || undefined,
        // 辅助模型
        fast_follow_chat: config.fast_follow_chat ?? true,
        fast_protocol: config.fast_protocol || 'openai',
        fast_model: config.fast_follow_chat ? config.model : config.fast_model || config.model,
        fast_base_url: config.fast_base_url || config.base_url,
        fast_api_key: '',
        fast_temperature: config.fast_temperature ?? 0.3,
        fast_max_tokens: config.fast_max_tokens ?? 900,
        // 辅助端点自己的推理旋钮与模态
        fast_reasoning_effort: config.fast_reasoning_effort ?? '',
        fast_thinking_mode: config.fast_thinking_mode ?? '',
        fast_thinking_budget: config.fast_thinking_budget || undefined,
        fast_anthropic_effort: config.fast_anthropic_effort ?? '',
        fast_modalities: config.fast_modalities?.length ? config.fast_modalities : ['text'],
      })
    }
  }, [config, form])

  async function save() {
    const v = await form.validateFields()
    setSaving(true)
    try {
      const patch: Record<string, unknown> = { ...v }
      if (!v.api_key) delete patch.api_key
      // 辅助模型的 Key：空字符串代表「不修改」，不能当成清空发过去。
      if (!v.fast_api_key) delete patch.fast_api_key
      // 跟随模式下不要提交独立字段，避免把用户之前填的独立配置覆盖掉。
      if (v.fast_follow_chat) {
        delete patch.fast_protocol
        delete patch.fast_base_url
        delete patch.fast_model
        delete patch.fast_temperature
        delete patch.fast_max_tokens
        // 推理旋钮与模态也一样：跟随型由后端 syncFast 统一成主模型的值，
        // 这里提交只会把「上次独立配置」的旧值写回去。
        delete patch.fast_reasoning_effort
        delete patch.fast_thinking_mode
        delete patch.fast_thinking_budget
        delete patch.fast_anthropic_effort
        delete patch.fast_modalities
      }
      await api.putConfig(patch)
      message.success('已保存，新配置立即生效')
      onSaved()
    } catch (e) {
      message.error(String(e))
    } finally {
      setSaving(false)
    }
  }

  async function testFast() {
    setTestingFast(true)
    setFastResult(null)
    try {
      const r = await api.testConfig('fast')
      if (r.ok) {
        setFastResult({ ok: true, msg: `辅助模型可用 · ${r.model} · ${r.elapsed} · 回复「${r.reply}」` })
      } else {
        setFastResult({ ok: false, msg: r.error || '连接失败' })
      }
    } catch (e) {
      setFastResult({ ok: false, msg: String(e) })
    } finally {
      setTestingFast(false)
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
          <div className="panel-desc" style={{ marginBottom: 14 }}>
            两条链路完全独立：左边是「主模型」，负责跟你说话；右边是「辅助模型」，负责内心评估、
            记忆编码和会话摘要。它们可以是两家不同的供应商、不同的 Key、不同的模型，
            <b>推理级别 / 思考预算 / 最大输出 / 模态也各归各</b>——因为很可能根本不是一个模型。
          </div>

          {/* 一整块共用一个 Form：两列的所有字段（含右上角的跟随开关）
              必须在同一个表单实例里，否则 Form.Item 找不到 form，
              开关点了也不会写进值里——实测过：aria-checked 变了但提交的
              patch 里没有 fast_follow_chat。 */}
          <Form form={form} layout="vertical">
          <div className="model-grid">
            {/* ---------- 左列：主模型 ---------- */}
            <div className="model-col">
              <div className="model-col-head">
                <span>主模型 · 对话</span>
                <Tag style={{ fontSize: 10 }}>{config?.model || '未配置'}</Tag>
              </div>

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
                    extra="可从供应商拉取列表后选，也支持模糊匹配（如 son4）"
                  >
                    <ModelPicker target="chat" hasKey={config?.has_key} placeholder="gpt-4o-mini" />
                  </Form.Item>
                </div>

                <Form.Item
                  name="base_url"
                  label="服务地址"
                  rules={[{ required: true, message: '请填写服务地址' }]}
                  extra="OpenAI 协议填到 /v1 为止；Anthropic 填到域名即可（自动补 /v1/messages）"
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

                {/* 推理：形状由这一列自己的协议决定。
                    OpenAI 只有「推理级别」（reasoning_effort）；
                    Anthropic 没有级别，只有三个独立旋钮：
                    思考模式（thinking.type）、思考深度（output_config.effort）、
                    思考预算（thinking.budget_tokens）。 */}
                <ReasoningFields
                  prefix=""
                  isAnthropic={isAnthropic}
                  levels={levels}
                  thinkingModes={thinkingModes}
                  efforts={efforts}
                />

                <ModalitiesField name="modalities" extra="勾选后才会注册对应工具（see_image / hear_audio / watch_video）。" />

              <div style={{ display: 'flex', gap: 10, alignItems: 'center', marginTop: 4, flexWrap: 'wrap' }}>
                <Button icon={<ApiOutlined />} onClick={test} loading={testing}>
                  测试主模型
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
            </div>

            {/* ---------- 右列：辅助模型 ---------- */}
            <div className="model-col">
              <div className="model-col-head">
                <span>辅助模型 · 内心评估 / 记忆 / 摘要</span>
                <Form.Item name="fast_follow_chat" valuePropName="checked" noStyle>
                  <Switch checkedChildren="使用主模型" unCheckedChildren="独立配置" />
                </Form.Item>
              </div>

              {followFast ? (
                <div className="model-col-idle">
                  <div>
                    默认跟随主模型：协议、地址、Key、模型、推理旋钮、模态全部直接用左边的。
                  </div>
                  <div style={{ marginTop: 8, color: 'var(--text-3)' }}>
                    当前生效：<b style={{ color: 'var(--text-1)' }}>{config?.fast_active_model || '未配置'}</b>
                    <br />
                    {config?.fast_active_url || '—'}
                  </div>
                  <div style={{ marginTop: 10 }}>
                    想把后台换成更便宜的小模型（对话用大模型）？把右上角切成「独立配置」。
                  </div>
                </div>
              ) : (
                <>
                    <div className="grid-2">
                      <Form.Item name="fast_protocol" label="协议">
                        <Select
                          options={[
                            { value: 'openai', label: 'OpenAI 兼容 (/chat/completions)' },
                            { value: 'anthropic', label: 'Anthropic (/v1/messages)' },
                          ]}
                        />
                      </Form.Item>
                      <Form.Item name="fast_model" label="模型名">
                        <ModelPicker
                          target="fast"
                          hasKey={config?.fast_has_key || config?.has_key}
                          placeholder="deepseek-chat / gpt-4o-mini"
                        />
                      </Form.Item>
                    </div>
                    <Form.Item name="fast_base_url" label="服务地址" extra="可以是完全不同的供应商">
                      <Input placeholder="https://api.deepseek.com/v1" />
                    </Form.Item>
                    <Form.Item
                      name="fast_api_key"
                      label="API Key"
                      extra={
                        config?.fast_has_key
                          ? `当前已配置：${config.fast_key_hint}（留空则保持不变）`
                          : '独立供应商的 Key；留空则沿用主模型的'
                      }
                    >
                      <Input.Password placeholder={config?.fast_has_key ? '留空保持不变' : 'sk-...'} />
                    </Form.Item>
                    <div className="grid-2">
                      <Form.Item name="fast_temperature" label="温度">
                        <Slider min={0} max={1.5} step={0.05} marks={{ 0.3: '默认' }} />
                      </Form.Item>
                      <Form.Item name="fast_max_tokens" label="单次最大输出 token">
                        <InputNumber min={128} max={32000} step={128} style={{ width: '100%' }} />
                      </Form.Item>
                    </div>

                    {/* 辅助端点自己的推理旋钮：按**它自己**的协议渲染，
                        绝不复用左边那一套——两家形状不同，混用会直接 400。 */}
                    <ReasoningFields
                      prefix="fast_"
                      isAnthropic={fastIsAnthropic}
                      levels={fastLevels}
                      thinkingModes={thinkingModes}
                      efforts={efforts}
                    />

                    <ModalitiesField
                      name="fast_modalities"
                      extra="和主模型分开配：辅助端点未必收图/音频。只影响辅助链路自己。"
                    />

                  <div style={{ display: 'flex', gap: 10, alignItems: 'center', flexWrap: 'wrap' }}>
                    <Button size="small" icon={<ApiOutlined />} onClick={() => void testFast()} loading={testingFast}>
                      测试辅助模型
                    </Button>
                    {fastResult && (
                      <span
                        style={{
                          fontSize: 12,
                          color: fastResult.ok ? 'var(--green)' : 'var(--rose)',
                          display: 'flex',
                          alignItems: 'center',
                          gap: 6,
                          minWidth: 0,
                        }}
                      >
                        {fastResult.ok ? <CheckCircleFilled /> : <CloseCircleFilled />}
                        <span style={{ wordBreak: 'break-all' }}>{fastResult.msg}</span>
                      </span>
                    )}
                  </div>
                </>
              )}
            </div>
          </div>

          </Form>

          <div style={{ display: 'flex', gap: 10, alignItems: 'center', marginTop: 16 }}>
            <Button type="primary" icon={<SaveOutlined />} onClick={save} loading={saving}>
              保存配置
            </Button>
            <span style={{ fontSize: 11.5, color: 'var(--text-3)' }}>
              两列的所有栏位一起保存，保存后立即生效
            </span>
          </div>
        </div>

        <Divider style={{ borderColor: 'var(--line)', margin: '22px 0 18px' }} />

        <div className="card">
          <div className="card-title">
            <ReloadOutlined style={{ marginRight: 8 }} />
            重试与轮数
          </div>
          <div className="panel-desc" style={{ marginBottom: 14 }}>
            请求失败（网络断开、429、5xx）时按配置重试；鉴权失败、参数错这类 4xx 不重试，
            避免反复消耗额度。间隔为 0 表示立刻重试。
            <br />
            工具轮数是模型在一轮对话里能连续调用工具的次数上限。做多步排错（连续跑几条命令、
            反复试错）时如果轮数用完，它会停下来——把它调大就能继续。
          </div>
          <Form form={form} layout="vertical">
            <div className="grid-2">
              <Form.Item
                name="max_retries"
                label="重试次数"
                extra="0 = 不重试。不设上限，填多少就试多少（4xx 仍然不重试）"
              >
                <InputNumber min={0} step={1} style={{ width: '100%' }} />
              </Form.Item>
              <Form.Item name="retry_interval_ms" label="重试间隔（毫秒）" extra="0 = 立刻重试，上限 60000">
                <InputNumber min={0} max={60000} step={100} style={{ width: '100%' }} />
              </Form.Item>
              <Form.Item
                name="max_rounds"
                label={
                  <span>
                    <ThunderboltOutlined style={{ marginRight: 6 }} />
                    单轮工具调用轮数上限
                  </span>
                }
                extra="默认 8，不设上限。轮数用尽时仍会再发一次不带工具的请求，让它把结论说完，不会半路停住。"
              >
                <InputNumber min={1} step={1} style={{ width: '100%' }} />
              </Form.Item>
            </div>
            <Button type="primary" icon={<SaveOutlined />} onClick={save} loading={saving}>
              保存
            </Button>
          </Form>
        </div>

        <div className="card" style={{ marginTop: 14 }}>
          <div className="card-title">
            <CodeOutlined style={{ marginRight: 8 }} />
            命令执行（bash 工具）
          </div>
          <div className="panel-desc" style={{ marginBottom: 14 }}>
            打开后贾维斯能在你的机器上真正执行命令：跑测试、看 git 状态、构建项目。
            命令继承你的环境变量与登录 PATH（nvm / homebrew / conda 装的工具都能用）。
          </div>
          <Form form={form} layout="vertical">
            <div className="grid-2">
              <Form.Item
                name="enable_bash"
                label="启用 bash 工具"
                valuePropName="checked"
                extra="关闭后模型看不到这个工具"
              >
                <Switch />
              </Form.Item>
              <Form.Item
                name="tool_shell"
                label="使用的 Shell"
                extra={
                  <>
                    留空则按平台自动选择（Windows 优先 pwsh 7 → PowerShell 5.1 → cmd → Git Bash；
                    macOS / Linux 优先 ash → bash → zsh → sh）。标灰的是没装。
                    {config?.tool_shell_fallback && (
                      <div style={{ color: 'var(--amber, #ffb454)', marginTop: 4 }}>
                        配置的 shell 不可用，已回退到 <b>{effectiveShellLabel}</b>。
                      </div>
                    )}
                    {!config?.tool_shell_fallback && config?.tool_shell_effective && (
                      <div style={{ marginTop: 4 }}>
                        当前生效：<b>{effectiveShellLabel}</b>
                      </div>
                    )}
                  </>
                }
              >
                <Select
                  allowClear
                  placeholder="自动选择"
                  options={(config?.shells ?? []).map((s) => ({
                    value: s.id,
                    disabled: !s.available,
                    label: (
                      <span>
                        {s.label}
                        {s.is_default ? ' · 默认' : ''}
                        {!s.available && ' · 未安装'}
                        {s.available && s.path ? (
                          <Tooltip title={s.path}>
                            <Tag style={{ marginLeft: 6, fontSize: 10 }}>{s.dialect}</Tag>
                          </Tooltip>
                        ) : null}
                      </span>
                    ),
                  }))}
                />
              </Form.Item>
            </div>
            <Button type="primary" icon={<SaveOutlined />} onClick={save} loading={saving}>
              保存
            </Button>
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
