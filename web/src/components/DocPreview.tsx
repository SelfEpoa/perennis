import { useEffect, useMemo, useState } from 'react'
import { Modal, Spin, Button, Space, Alert, Segmented, Tooltip, Tag, Switch } from 'antd'
import {
  FilePdfOutlined,
  FileWordOutlined,
  FileTextOutlined,
  FileExcelOutlined,
  GlobalOutlined,
  DownloadOutlined,
  ExportOutlined,
  ReloadOutlined,
  TableOutlined,
  CodeOutlined,
  NumberOutlined,
  ReadOutlined,
} from '@ant-design/icons'
// mammoth / xlsx / react-markdown 都**按需动态加载**：
// 它们加起来 1.4MB+，而绝大多数分享是图片和音频，一上来就全塞进首屏不值得。
// 实测：静态 import 时单包从 1.51MB 涨到 1.89MB（gzip 606KB）。
import type * as XLSXType from 'xlsx'
import {
  type Delimiter,
  CodeView,
  JsonView,
  TableView,
  detectDelimiter,
  looksLikeTable,
  parseDelimited,
  stripBOM,
} from './PreviewBody'
import { useElementSize } from '../useSize'

// 文档预览。
//
// 分三类渲染路径：
//
//   1. 交给浏览器原生能力：PDF（内建阅读器）、图片/音频/视频（对应标签）。
//   2. 在**浏览器内存里**解析，不经过任何服务器：
//      - xlsx / xls / ods → SheetJS 解析成行，用表格组件渲染；
//      - docx → mammoth 转 HTML 片段，进 sandbox iframe；
//      - csv / tsv / 分隔文本 → 自己按 RFC4180 切分；
//      - json / 代码 / markdown / 纯文本 → 对应渲染器。
//      文件内容不出本机，这对「分享私人报表」是必须的。
//   3. HTML → **空源** sandbox iframe（不给 allow-same-origin / allow-scripts），
//      一个恶意网页最多把自己渲染坏，动不了主页面。
//
// 预览格式可以由**模型指定**（share 工具新增 preview 参数）。原因见
// store.Share.Preview：扩展名与 MIME 经常骗人（.xls 其实是 HTML 表、
// .txt 是 CSV、.log 是 JSON），只有读过内容的一方才知道该怎么渲染。
// 模型没指定时按扩展名/MIME 兜底，再不行就嗅探内容。
//
// 缩放：**只缩放内容，不缩放容器**。早期版本给 iframe 设 width:${zoom}%，
// 150% 时内容比弹窗还宽，直接把弹窗撑破、右侧按钮被挤出屏幕——
// 现在统一用 CSS `zoom`/`transform` 作用在内容层，容器永远 100%。

export type DocKind =
  | 'pdf'
  | 'docx'
  | 'sheet'
  | 'table'
  | 'json'
  | 'code'
  | 'markdown'
  | 'html'
  | 'text'
  | 'image'
  | 'audio'
  | 'video'
  | 'unknown'

/** 模型可以指定的预览格式（与 agent.PreviewFormats 一一对应）。 */
const PREVIEW_FORMATS = [
  'table',
  'csv',
  'tsv',
  'json',
  'text',
  'code',
  'markdown',
  'html',
  'pdf',
  'docx',
  'image',
  'audio',
  'video',
] as const
export type PreviewFormat = (typeof PREVIEW_FORMATS)[number]

/** 把模型给的格式折成内部 DocKind；不认识返回 null。 */
export function kindFromPreview(p?: string): DocKind | null {
  if (!p) return null
  const v = String(p).toLowerCase().replace(/^\./, '')
  if (!(PREVIEW_FORMATS as readonly string[]).includes(v)) return null
  switch (v) {
    case 'table':
    case 'csv':
    case 'tsv':
      return 'table'
    case 'json':
      return 'json'
    case 'text':
      return 'text'
    case 'code':
      return 'code'
    case 'markdown':
      return 'markdown'
    case 'html':
      return 'html'
    case 'pdf':
      return 'pdf'
    case 'docx':
      return 'docx'
    case 'image':
      return 'image'
    case 'audio':
      return 'audio'
    case 'video':
      return 'video'
  }
  return null
}

/**
 * 把「模型指定的格式」与「扩展名/MIME 推断」合并成最终类型。
 *
 * 模型的话通常更准（它读过内容），但有一类情况必须听文件的：
 * **二进制表格容器**（.xlsx/.xls/.ods 是 ZIP 包）不能被当成 `table`。
 * `table` 在预览里是「分隔文本表格」的意思，会走 `fetch().text()` 把
 * ZIP 当字符读，结果是整表乱码。模型看到表格就填 `table` 很常见，
 * 所以这里做一次类型矫正：二进制表格一律走 `sheet`（SheetJS 解析）。
 * docx / pdf 同理，它们都不能当文本读。
 */
export function resolveKind(preview?: string, mime?: string, name?: string): DocKind | null {
  const fromModel = kindFromPreview(preview)
  const byFile = docKindOf(mime, name)
  if (!fromModel) return byFile
  const binaryContainer = byFile === 'sheet' || byFile === 'docx' || byFile === 'pdf'
  const textish = fromModel === 'table' || fromModel === 'text' || fromModel === 'code' || fromModel === 'json'
  if (binaryContainer && textish) return byFile
  return fromModel
}

/** 按 MIME 与扩展名判断文档类型（模型没给提示时的兜底）。 */
export function docKindOf(mime?: string, name?: string): DocKind {
  const m = (mime || '').toLowerCase()
  const base = (name || '').split(/[?#]/)[0]
  const ext = base.split('.').pop()?.toLowerCase() || ''
  if (m === 'application/pdf' || ext === 'pdf') return 'pdf'
  if (
    m === 'application/vnd.openxmlformats-officedocument.wordprocessingml.document' ||
    ext === 'docx'
  ) {
    return 'docx'
  }
  // 表格：xlsx/xls/ods 以及 Excel 的各种「其实是标记语言」的老后缀
  if (
    m.includes('spreadsheetml') ||
    m === 'application/vnd.ms-excel' ||
    m === 'application/vnd.oasis.opendocument.spreadsheet' ||
    ['xlsx', 'xlsm', 'xls', 'ods', 'xlsb'].includes(ext)
  ) {
    return 'sheet'
  }
  // CSV / TSV 走表格渲染，不是纯文本——这是用户点名要的。
  if (
    m === 'text/csv' ||
    m === 'text/tab-separated-values' ||
    m === 'text/tsv' ||
    ['csv', 'tsv', 'tab', 'psv'].includes(ext)
  ) {
    return 'table'
  }
  if (m === 'application/json' || ext === 'json' || ext === 'jsonl' || ext === 'ndjson') return 'json'
  if (['md', 'markdown'].includes(ext) || m === 'text/markdown') return 'markdown'
  if (m === 'text/html' || ext === 'html' || ext === 'htm') return 'html'
  if (['go', 'ts', 'tsx', 'js', 'jsx', 'py', 'sh', 'rs', 'java', 'c', 'cpp', 'h', 'rb', 'php', 'sql', 'css', 'yaml', 'yml', 'toml', 'ini', 'conf', 'xml'].includes(ext)) {
    return 'code'
  }
  if (m.startsWith('image/')) return 'image'
  if (m.startsWith('audio/')) return 'audio'
  if (m.startsWith('video/')) return 'video'
  if (
    m.startsWith('text/') ||
    ['txt', 'log', 'csvx', 'text', 'nfo'].includes(ext)
  ) {
    return 'text'
  }
  return 'unknown'
}

/** 这个类型是否支持弹窗预览。 */
export function canPreview(mime?: string, name?: string, preview?: string): boolean {
  const k = kindFromPreview(preview) ?? docKindOf(mime, name)
  return k !== 'unknown'
}

export function docIcon(kind: DocKind) {
  switch (kind) {
    case 'pdf':
      return <FilePdfOutlined />
    case 'docx':
      return <FileWordOutlined />
    case 'sheet':
    case 'table':
      return <FileExcelOutlined />
    case 'html':
      return <GlobalOutlined />
    case 'json':
      return <NumberOutlined />
    case 'code':
      return <CodeOutlined />
    case 'markdown':
      return <ReadOutlined />
    default:
      return <FileTextOutlined />
  }
}

interface Props {
  open: boolean
  url: string
  title: string
  mime?: string
  /** 模型指定的预览格式（Share.preview）；留空则按扩展名/MIME 兜底。 */
  preview?: string
  onClose: () => void
}

export default function DocPreview({ open, url, title, mime, preview, onClose }: Props) {
  // 最终采用的类型：模型说的 > 扩展名/MIME > 加载后嗅探
  const explicit = useMemo(() => resolveKind(preview, mime, title), [preview, mime, title])
  // 模型指定了一个格式、但被文件类型矫正掉了（比如给 .xlsx 填 table），
  // 这时不应再显示「由 AI 指定」——实际生效的不是它的选择。
  const modelChoiceHonored = useMemo(
    () => !!kindFromPreview(preview) && kindFromPreview(preview) === explicit,
    [preview, explicit],
  )
  const guessed = useMemo(() => docKindOf(mime, title), [mime, title])
  const [kind, setKind] = useState<DocKind>(explicit ?? guessed)
  const [loading, setLoading] = useState(false)
  const [error, setError] = useState('')
  const [html, setHtml] = useState('')
  const [text, setText] = useState('')
  const [rows, setRows] = useState<string[][] | null>(null)
  const [delim, setDelim] = useState<Delimiter | null>(null)
  const [zoom, setZoom] = useState(100)
  const [nonce, setNonce] = useState(0)
  // HTML 预览默认放行脚本（交互网页的意义就在这里）；用户可随时关掉。
  const [allowScripts, setAllowScripts] = useState(true)
  // 实测预览区宽度：iframe 的保底宽度必须由 JS 算好再写成具体 px。
  //
  // 为什么不能用纯 CSS：Safari（尤其 iOS WKWebView）在计算 iframe 的
  // 内部布局视口时不认父级的 min-width——CSS 把 iframe 元素视觉上撑到
  // 360px 了，但它内部的 viewport 仍是压缩后的父宽（实测 198px），
  // 文档按 198px 排版完再被横向拉宽，看起来就是「内容挤成一条竖线、
  // 右边全空」。Chrome 上无此问题，所以桌面端怎么模拟都正常。
  // 用 JS 测出可用宽度、取 max(保底, 容器宽) 再写死给 iframe，跨引擎一致。
  const { ref: bodyRef, size: bodySize } = useElementSize<HTMLDivElement>({ w: 0, h: 0 })

  useEffect(() => {
    if (!open) return
    setError('')
    setHtml('')
    setText('')
    setRows(null)
    setDelim(null)
    setZoom(100)
    setAllowScripts(true)
    setNonce((n) => n + 1)

    const initial = explicit ?? guessed
    setKind(initial)
    // 这几种完全不需要预取：浏览器自己能显示，或模型已明确说明类型。
    if (initial === 'pdf' || initial === 'image' || initial === 'audio' || initial === 'video') return

    let alive = true
    setLoading(true)
    ;(async () => {
      try {
        const res = await fetch(url)
        if (!res.ok) throw new Error(`加载失败 (${res.status})`)

        // 表格二进制：SheetJS 吃 ArrayBuffer，转成二维数组交给统一表格组件。
        if (initial === 'sheet' || initial === 'docx') {
          const buf = await res.arrayBuffer()
          if (!alive) return
          if (initial === 'docx') {
            const mammoth = (await import('mammoth')).default
            const out = await mammoth.convertToHtml({ arrayBuffer: buf })
            if (!alive) return
            setHtml(out.value || '<p>（这个文档没有可提取的文字）</p>')
          } else {
            const XLSX: typeof XLSXType = await import('xlsx')
            const wb = XLSX.read(buf, { type: 'array' })
            const first = wb.SheetNames[0]
            if (!first) throw new Error('这个表格里没有任何工作表')
            const sheet = wb.Sheets[first]
            // blankrows=true 保留空行，否则行号会跟原始表格对不上。
            const matrix = XLSX.utils.sheet_to_json<string[]>(sheet, {
              header: 1,
              raw: false,
              defval: '',
              blankrows: true,
            }) as unknown as string[][]
            if (!alive) return
            setRows(matrix.map((r) => (Array.isArray(r) ? r.map((c) => String(c ?? '')) : [])))
            // 其它工作表在标题上提示一下，避免用户以为数据丢了。
            if (wb.SheetNames.length > 1) {
              setText(`其它工作表：${wb.SheetNames.slice(1).join(' / ')}`)
            }
          }
          return
        }

        const raw = stripBOM(await res.text())
        if (!alive) return

        if (initial === 'html') {
          setHtml(raw)
          return
        }
        if (initial === 'table') {
          const d = detectDelimiter(raw) ?? ','
          setDelim(d)
          setRows(parseDelimited(raw, d))
          return
        }
        if (initial === 'text' || initial === 'code' || initial === 'json' || initial === 'markdown') {
          // 模型只说「这是文本」时再嗅一次：
          // 一个 .txt 里可能有规整的分隔表，直接按表格展示比一大片原文有用。
          if (initial === 'text') {
            const probe = looksLikeTable(raw)
            if (probe.ok) {
              setDelim(probe.delim)
              setRows(parseDelimited(raw, probe.delim ?? ','))
              setKind('table')
              return
            }
            // 看着像 JSON（首尾是 {} / []）就格式化，比一行到底好读。
            const t = raw.trim()
            if ((t.startsWith('{') && t.endsWith('}')) || (t.startsWith('[') && t.endsWith(']'))) {
              setKind('json')
            }
          }
          setText(raw)
          return
        }
        setText(raw)
      } catch (e) {
        if (alive) setError(String(e))
      } finally {
        if (alive) setLoading(false)
      }
    })()
    return () => {
      alive = false
    }
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [open, url, explicit, guessed])

  // 模型指定的表格分隔符优先于推断：它读过内容，知道是分号还是制表符。
  const effectiveDelim: Delimiter = useMemo(() => {
    if (preview === 'tsv') return '\t'
    if (preview === 'csv') return ','
    return delim ?? ','
  }, [preview, delim])

  const srcDoc = useMemo(() => (kind === 'docx' ? wrapHTML(html) : html), [kind, html])

  const filename = title || url.split('/').pop() || '文档'
  // 只有「会被内容撑宽」的类型才需要缩放控件：
  // 表格/文本/代码/文档/网页要缩放；图片有自己的查看器；音视频没有「缩放」概念。
  // sheet 与 table 是同一套表格渲染，标签统一叫「表格」。
  const shown: DocKind = kind === 'sheet' ? 'table' : kind
  // 只有「会被内容撑宽」的类型才需要缩放控件：
  // 表格/文本/代码/文档/网页要缩放；图片有自己的查看器；音视频没有「缩放」概念。
  const canZoom =
    shown === 'docx' || shown === 'html' || shown === 'text' || shown === 'code' ||
    shown === 'json' || shown === 'markdown' || shown === 'table'

  return (
    <Modal
      open={open}
      onCancel={onClose}
      width="min(1180px, 94vw)"
      title={
        // 用 flex 而不是 antd 的 Space：Space 不换行，窄屏上文件名 + 两个标签
        // 必然溢出（320px 实测「由 AI 指定」被切掉一半）。
        // 文件名可收缩（min-width:0 + ellipsis），标签 flex:none 不被压扁。
        <div className="doc-title">
          {docIcon(shown)}
          <span className="doc-title-name">{filename}</span>
          <Tag className="doc-title-tag">{KIND_LABEL[shown] || '文件'}</Tag>
          {modelChoiceHonored && (
            <Tooltip title="这个预览方式由贾维斯按文件内容指定，而不是仅凭扩展名">
              <Tag color="blue" className="doc-title-tag">
                由 AI 指定
              </Tag>
            </Tooltip>
          )}
        </div>
      }
      footer={
        <Space>
          <Tooltip title="在新标签页里用浏览器原生方式打开">
            <Button icon={<ExportOutlined />} href={url} target="_blank" rel="noreferrer">
              新标签打开
            </Button>
          </Tooltip>
          <Button icon={<DownloadOutlined />} href={url} download={filename}>
            下载
          </Button>
          <Button type="primary" onClick={onClose}>
            关闭
          </Button>
        </Space>
      }
      styles={{ body: { padding: 0 } }}
      destroyOnClose
    >
      <div className="doc-preview">
        <div className="doc-preview-bar">
          <span className="doc-kind-tag">{KIND_LABEL[shown] || '文件'}</span>
          {shown === 'table' && rows && rows.length > 0 && effectiveDelim !== ',' && (
            <span className="doc-sep-hint">
              分隔符：{effectiveDelim === '\t' ? '制表符' : effectiveDelim === ';' ? '分号' : '竖线'}
            </span>
          )}
          <span className="doc-preview-spacer" />
          {shown === 'html' && (
            <Tooltip
              title={
                allowScripts
                  ? '网页在隔离沙箱内运行：脚本与点击都可用，但它读不到本站的 cookie / localStorage / 页面 DOM'
                  : '已关闭脚本：只剩静态渲染，按钮和动态内容不会生效'
              }
            >
              <span className="doc-script-toggle">
                <Switch size="small" checked={allowScripts} onChange={setAllowScripts} />
                <span>允许脚本</span>
              </span>
            </Tooltip>
          )}
          {canZoom && (
            <Segmented
              size="small"
              value={zoom}
              onChange={(v) => setZoom(Number(v))}
              options={[
                { label: '75%', value: 75 },
                { label: '100%', value: 100 },
                { label: '125%', value: 125 },
                { label: '150%', value: 150 },
              ]}
            />
          )}
          <Tooltip title="重新加载">
            <Button
              size="small"
              type="text"
              icon={<ReloadOutlined />}
              onClick={() => {
                setNonce((n) => n + 1)
                setError('')
              }}
            />
          </Tooltip>
        </div>

        {error && (
          <Alert
            type="error"
            showIcon
            message="预览失败"
            description={
              <span>
                {error}
                <br />
                可以点下面的「新标签打开」交给浏览器自己处理，或直接下载。
              </span>
            }
            style={{ margin: 12 }}
          />
        )}

        <div className="doc-preview-body" ref={bodyRef}>
          {shown === 'pdf' && (
            <iframe
              key={`pdf-${nonce}`}
              className="doc-frame"
              src={`${url}#view=FitH`}
              title={filename}
            />
          )}

          {shown === 'docx' && (
            <ZoomBox zoom={zoom} flow flowWidth={bodySize.w}>
              <iframe
                key={`docx-${nonce}`}
                className="doc-frame doc-frame-flow"
                sandbox=""
                srcDoc={srcDoc}
                title={filename}
              />
            </ZoomBox>
          )}

          {shown === 'html' && (
            <ZoomBox zoom={zoom} flow flowWidth={bodySize.w}>
              <iframe
                key={`html-${nonce}-${allowScripts ? 'js' : 'static'}`}
                className="doc-frame doc-frame-flow"
                // 交互网页必须在沙箱里放行脚本，否则分享来的 HTML 只是个死图：
                // onclick 不响应、初始数据不填充、连「共 N 个」都是 0。
                //
                // 但**绝不同时给 allow-same-origin**：那两者共存等于没沙箱——
                // 同源文档能从内部访问 frameElement 并把自己的 sandbox 属性摘掉，
                // 拿回完整同源权限（读本站 DOM / cookie / localStorage）。
                // 只给 allow-scripts 时文档处于**不透明源**（opaque origin）：
                // 脚本能跑，但 document.cookie 为空、localStorage 抛错、
                // 拿不到父页面任何东西。
                //
                // allow-forms / allow-popups / allow-modals 是为了让真实的交互页
                // 能用：表单提交、target=_blank 链接、alert/confirm。
                sandbox={
                  allowScripts
                    ? 'allow-scripts allow-forms allow-popups allow-modals allow-downloads'
                    : ''
                }
                srcDoc={allowScripts ? injectStorageShim(srcDoc) : srcDoc}
                title={filename}
              />
            </ZoomBox>
          )}

          {shown === 'table' && rows && (
            <ZoomBox zoom={zoom} scroll>
              <TableView rows={rows} />
            </ZoomBox>
          )}

          {shown === 'json' && (
            <ZoomBox zoom={zoom} scroll>
              <JsonView text={text} />
            </ZoomBox>
          )}

          {shown === 'code' && (
            <ZoomBox zoom={zoom} scroll>
              <CodeView text={text} />
            </ZoomBox>
          )}

          {shown === 'markdown' && (
            <ZoomBox zoom={zoom} scroll>
              <div className="doc-markdown"><MarkdownLazy text={text} /></div>
            </ZoomBox>
          )}

          {shown === 'text' && (
            <ZoomBox zoom={zoom} scroll>
              <pre className="doc-text">{text}</pre>
            </ZoomBox>
          )}

          {shown === 'image' && (
            <div className="doc-media">
              <img src={url} alt={filename} />
            </div>
          )}

          {shown === 'audio' && (
            <div className="doc-media">
              <audio src={url} controls style={{ width: '80%' }} />
            </div>
          )}

          {shown === 'video' && (
            <div className="doc-media">
              <video src={url} controls playsInline style={{ maxHeight: '70vh' }} />
            </div>
          )}

          {shown === 'unknown' && (
            <div className="doc-unknown">
              <FileTextOutlined style={{ fontSize: 34, opacity: 0.5 }} />
              <div>这种类型没法在页面里预览，下载到本地打开吧。</div>
              <Button type="primary" icon={<DownloadOutlined />} href={url} download={filename}>
                下载
              </Button>
            </div>
          )}

          {loading && (
            <div className="doc-loading">
              <Spin tip="正在解析文档…" />
            </div>
          )}
        </div>
      </div>
    </Modal>
  )
}

/**
 * 缩放容器。
 *
 * **关键**：缩放只作用在内容层，容器始终 100% 宽。
 * 早期版本给 iframe 设 `width: ${zoom}%`，150% 时内容比弹窗还宽，
 * 直接把弹窗撑破、右侧按钮被挤出屏幕（用户报的第二个问题）。
 *
 * 用 `zoom` 而不是 `transform: scale()`：
 *   - transform 不改变布局尺寸，缩到 150% 后内容仍然按 100% 排版，
 *     只是被放大画出来，右侧会溢出到视口外；
 *   - `zoom` 会真正参与布局计算（CSS Zoom 已进标准，Chrome/Safari/Firefox 均支持），
 *     放大后容器会变宽，由外层 `overflow:auto` 提供滚动条。
 */
/** 网页/文档预览的保底宽度（CSS 像素）。 */
const FLOW_MIN_WIDTH = 360

function ZoomBox({
  zoom,
  scroll,
  flow,
  flowWidth,
  children,
}: {
  zoom: number
  scroll?: boolean
  /** flow：内容是一个会自适宽度的文档（iframe），窄屏下要保底宽度 + 横向滚动 */
  flow?: boolean
  /** flow 模式下由外部实测出的容器宽度；iframe 会按它取保底宽度 */
  flowWidth?: number
  children: React.ReactNode
}) {
  return (
    <div
      className={`doc-zoom-box${scroll ? ' doc-zoom-scroll' : ''}${flow ? ' doc-zoom-flow' : ''}`}
    >
      <div
        className="doc-zoom-inner"
        style={
          flow
            ? {
                // flow（iframe 文档）：**不用 CSS zoom**，改成直接给 iframe 一个
                // 算好的像素宽度。理由见下方 width 的注释——把 zoom 作用在
                // iframe 祖先链上是跨引擎行为不一致的写法，Safari / WKWebView
                // 上尤其容易把内部视口算错，表现为内容被压成一条窄条。
                // 这里让「缩放」只作用于宽度：width = 容器宽 × zoom（不低于保底）。
                ...(flowWidth
                  ? ({
                      '--doc-flow-w': `${Math.max(
                        FLOW_MIN_WIDTH,
                        Math.round((flowWidth * zoom) / 100),
                      )}px`,
                    } as React.CSSProperties)
                  : {}),
              }
            : { zoom: `${zoom}%` }
        }
      >
        {children}
      </div>
    </div>
  )
}

const KIND_LABEL: Record<DocKind, string> = {
  pdf: 'PDF',
  docx: 'Word',
  sheet: '表格',
  table: '表格',
  json: 'JSON',
  code: '代码',
  markdown: 'Markdown',
  html: '网页',
  text: '文本',
  image: '图片',
  audio: '音频',
  video: '视频',
  unknown: '文件',
}

/**
 * 给沙箱里的网页装一个存储垫片。
 *
 * 沙箱不给 `allow-same-origin` 时，文档处于**不透明源**（opaque origin），
 * 此时 `window.localStorage` 一碰就抛 `SecurityError`：
 * 只要页面写过 `localStorage.getItem('x')`（哪怕是主题切换），
 * 整段脚本就在那一行崩掉，后面的初始化全不执行——
 * 表现就是「页面能看、但点不动、数字全 0」，和被禁脚本一模一样。
 *
 * 所以注入一个内存版 Storage：API 形状一致（getItem/setItem/removeItem/
 * clear/key/length + 属性式读写 + storage 事件），只是不落盘。
 * 刷新后状态丢失——对一个**预览**来说这是正确且唯一安全的语义：
 * 真正持久化就意味着与本站同源。
 *
 * 垫片必须在页面脚本**之前**跑，所以插在 `<head>` 开头；
 * 用 `Object.defineProperty` 覆写是因为直接赋值在某些浏览器里会被忽略。
 */
function injectStorageShim(doc: string) {
  // 已经有 <head> 的就在它后面插，没有就补一个 head。
  const anchor = /<head[^>]*>/i.exec(doc)
  const injectAt = anchor ? anchor.index + anchor[0].length : 0
  const head = anchor ? '' : '<head>'
  const closeHead = anchor ? '' : '</head>'
  return (
    doc.slice(0, injectAt) +
    head +
    STORAGE_SHIM +
    closeHead +
    doc.slice(injectAt)
  )
}

// 内存版 Storage。写成独立的 <script> 字符串，因为它必须在目标页面的
// 脚本之前执行，不能用 React 层的东西（那里已经晚了一步）。
const STORAGE_SHIM = `<script>(function(){
  function makeStore(){
    var m = Object.create(null);
    var api = {
      getItem: function(k){ k = String(k); return k in m ? m[k] : null; },
      setItem: function(k, v){ m[String(k)] = String(v); },
      removeItem: function(k){ delete m[String(k)]; },
      clear: function(){ m = Object.create(null); },
      key: function(i){ return Object.keys(m)[i] || null; }
    };
    Object.defineProperty(api, 'length', { get: function(){ return Object.keys(m).length; } });
    return api;
  }
  function install(name){
    var store = makeStore();
    try {
      Object.defineProperty(window, name, { configurable: true, get: function(){ return store; } });
    } catch(e){
      try { window[name] = store; } catch(e2){}
    }
  }
  install('localStorage');
  install('sessionStorage');
  // document.cookie 在不透明源里本来就读写不了，给一个不抛错的空实现。
  try {
    Object.defineProperty(document, 'cookie', {
      configurable: true,
      get: function(){ return ''; },
      set: function(){}
    });
  } catch(e){}
})();</script>`;

/** 把 mammoth 产出的片段包成一份可读的深色文档。 */
function wrapHTML(body: string) {
  return `<!doctype html><html><head><meta charset="utf-8"><style>
  :root { color-scheme: dark; }
  body {
    margin: 0; padding: 28px 34px;
    background: #0f1620; color: #dfe7f2;
    font-family: -apple-system, 'Segoe UI', 'PingFang SC', 'Microsoft YaHei', sans-serif;
    font-size: 14px; line-height: 1.85;
    max-width: 820px; margin-left: auto; margin-right: auto;
  }
  h1 { font-size: 1.7em; margin: 1.1em 0 .5em; font-weight: 600; }
  h2 { font-size: 1.35em; margin: 1.3em 0 .5em; font-weight: 600; }
  h3 { font-size: 1.15em; margin: 1.1em 0 .4em; font-weight: 600; }
  p { margin: .7em 0; }
  a { color: #6cb2ff; }
  table { border-collapse: collapse; margin: 1em 0; width: 100%; }
  th, td { border: 1px solid #2a3749; padding: 7px 11px; text-align: left; }
  th { background: #17202e; font-weight: 600; }
  img { max-width: 100%; height: auto; border-radius: 8px; }
  pre, code { background: #151d29; border-radius: 6px; }
  pre { padding: 12px 14px; overflow-x: auto; }
  blockquote { margin: 1em 0; padding: .3em 1em; border-left: 3px solid #2a3749; color: #9fb0c7; }
  ul, ol { padding-left: 1.4em; }
  hr { border: none; border-top: 1px solid #2a3749; margin: 1.4em 0; }
  </style></head><body>${body}</body></html>`
}

/**
 * Markdown 渲染（按需加载 react-markdown + remark-gfm）。
 *
 * 这两个库约 200KB，而 Markdown 分享占比不高，没必要进首屏。
 * 加载期间先显示原文——比转圈好：用户至少能开始读。
 */
function MarkdownLazy({ text }: { text: string }) {
  const [mods, setMods] = useState<{
    MD: typeof import('react-markdown').default
    gfm: typeof import('remark-gfm').default
  } | null>(null)
  useEffect(() => {
    let alive = true
    ;(async () => {
      const [md, gfm] = await Promise.all([import('react-markdown'), import('remark-gfm')])
      if (alive) setMods({ MD: md.default, gfm: gfm.default })
    })()
    return () => {
      alive = false
    }
  }, [])
  if (!mods) return <pre className="doc-text">{text}</pre>
  const MD = mods.MD
  return <MD remarkPlugins={[mods.gfm]}>{text}</MD>
}
