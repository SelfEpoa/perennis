import { useMemo, useState } from 'react'
import { Image, Modal, message } from 'antd'
import {
  FileImageOutlined,
  AudioOutlined,
  VideoCameraOutlined,
  FileOutlined,
  CloseOutlined,
} from '@ant-design/icons'
import type { Attachment } from '../types'
import DocPreview, { canPreview, docIcon, docKindOf } from './DocPreview'

// 附件展示与预览。
//
// 预览直接用 antd 自带的 Image / Image.PreviewGroup，不再自造 Modal：
// 它自带缩放、旋转、左右切换、下载工具栏，和站内其它 antd 组件风格统一。
//   - 图片：渲染缩略图，点开进预览层；同一条消息里的多张图归到一个 Group，可左右翻。
//   - 其它类型：点了弹一个「无法在线预览，是否下载」的确认框。
// 服务端给非图片类型带 Content-Disposition: attachment，所以即便直接打开也会下载。

/** 字节数 -> 人读的大小（与后端同口径）。 */
export function fmtSize(n: number): string {
  if (!n || n < 0) return '未知'
  if (n < 1024) return `${n}B`
  if (n < 1024 * 1024) return `${(n / 1024).toFixed(1)}KB`
  return `${(n / (1024 * 1024)).toFixed(1)}MB`
}

/** 附件类型图标。 */
export function kindIcon(kind: string) {
  switch (kind) {
    case 'image':
      return <FileImageOutlined />
    case 'audio':
      return <AudioOutlined />
    case 'video':
      return <VideoCameraOutlined />
    default:
      return <FileOutlined />
  }
}

/**
 * 附件可访问地址。
 *
 * 新上传的元数据后端会直接给 url；历史消息（加这个字段之前落的库）只有 path，
 * 这里按文件名拼回 /api/uploads/<base> 兼容，否则老对话里的图都点不开。
 */
export function fileURL(a: Attachment): string {
  if (a.url) return a.url
  if (!a.path) return ''
  const base = a.path.split(/[\\/]/).pop() || ''
  return base ? `/api/uploads/${encodeURIComponent(base)}` : ''
}

/** 只有真能取到地址的图片才进预览。 */
function isImage(a: Attachment) {
  return a.kind === 'image' && !!fileURL(a)
}

function download(url: string, name: string) {
  const el = document.createElement('a')
  el.href = url
  el.download = name
  el.rel = 'noopener'
  document.body.appendChild(el)
  el.click()
  el.remove()
}

/** 非图片附件：点了提示下载。 */
export function promptDownload(a: Attachment) {
  const href = fileURL(a)
  if (!href) {
    message.info('这个附件没有可访问的地址，可能已被清理')
    return
  }
  Modal.confirm({
    title: '无法在线预览',
    content: `${a.name}（${a.mime || '未知类型'}，${fmtSize(a.size)}）不支持在页面里直接打开，下载到本地查看？`,
    okText: '下载',
    cancelText: '算了',
    centered: true,
    onOk: () => download(href, a.name),
  })
}

/** 缩略图的统一尺寸。 */
const THUMB = 76

/**
 * 历史消息里的附件区。
 *
 * 图片用 antd Image 缩略图，整条消息内的图片共用一个 PreviewGroup，
 * 于是预览层里可以直接左右翻看这条消息附的所有图。
 */
export function MessageAttachments({ items }: { items: Attachment[] }) {
  const images = useMemo(() => items.filter(isImage), [items])
  const others = useMemo(() => items.filter((a) => !isImage(a)), [items])

  return (
    <div className="msg-attachments">
      {images.length === 1 && (
        <Image
          src={fileURL(images[0])}
          alt={images[0].name}
          width={THUMB}
          height={THUMB}
          className="attach-thumb"
          style={{ objectFit: 'cover', borderRadius: 8, cursor: 'zoom-in' }}
          preview={{ mask: '查看' }}
        />
      )}
      {images.length > 1 && (
        <Image.PreviewGroup
          preview={{ toolbarRender: undefined }}
          items={images.map((a) => fileURL(a))}
        >
          {images.map((a) => (
            <Image
              key={a.url || a.path || a.name}
              src={fileURL(a)}
              alt={a.name}
              width={THUMB}
              height={THUMB}
              className="attach-thumb"
              style={{ objectFit: 'cover', borderRadius: 8, cursor: 'zoom-in' }}
              preview={{ mask: '查看' }}
            />
          ))}
        </Image.PreviewGroup>
      )}
      {others.map((a) => (
        <OtherAttachment key={a.url || a.path || a.name} a={a} />
      ))}
    </div>
  )
}

/**
 * 非图片附件。
 *
 * PDF / Word / HTML / 文本可以直接弹窗预览（Word 在浏览器里用 mammoth 解析），
 * 其它类型退回「提示下载」。
 */
function OtherAttachment({ a }: { a: Attachment }) {
  const [open, setOpen] = useState(false)
  const href = fileURL(a)
  const previewable = !!href && canPreview(a.mime, a.name)
  return (
    <>
      <span
        className="msg-attach attach-clickable"
        title={`${a.name} · ${a.mime || '未知类型'} · ${fmtSize(a.size)}${previewable ? ' · 点击预览' : ''}`}
        onClick={() => (previewable ? setOpen(true) : promptDownload(a))}
      >
        {previewable ? docIcon(docKindOf(a.mime, a.name)) : kindIcon(a.kind)}
        <span className="attach-name">{a.name}</span>
      </span>
      {previewable && (
        <DocPreview open={open} url={href} title={a.name} mime={a.mime} onClose={() => setOpen(false)} />
      )}
    </>
  )
}

/**
 * 输入框上方的待发送附件。
 *
 * 图片显示真实缩略图（一眼确认是不是要发的那张），其它类型显示图标 chip。
 * 每张图独立预览即可——待发送区通常只有一两张。
 */
export function PendingChip({ a, onRemove }: { a: Attachment; onRemove: () => void }) {
  const href = fileURL(a)
  const img = isImage(a)
  const [open, setOpen] = useState(false)
  // 待发送区也能预览文档：选了 PDF/Word 之后先看一眼是不是要发的那份。
  const previewable = !img && !!href && canPreview(a.mime, a.name)

  return (
    <>
    <div
      className={`attach-chip attach-clickable${img ? ' attach-chip-img' : ''}`}
      title={`${a.name} · ${a.mime || '未知类型'} · ${fmtSize(a.size)}`}
      onClick={() => {
        if (img) return
        if (previewable) setOpen(true)
        else promptDownload(a)
      }}
    >
      {img ? (
        <Image
          src={href}
          alt={a.name}
          width={26}
          height={26}
          style={{ objectFit: 'cover', borderRadius: 4, cursor: 'zoom-in' }}
          preview={{ mask: null }}
        />
      ) : (
        <span className="attach-icon">{kindIcon(a.kind)}</span>
      )}
      <span className="attach-name">{a.name}</span>
      <span className="attach-size">{fmtSize(a.size)}</span>
      <button
        className="attach-del"
        onClick={(e) => {
          e.stopPropagation()
          onRemove()
        }}
        aria-label={`移除 ${a.name}`}
        title="移除"
      >
        <CloseOutlined />
      </button>
    </div>
    {previewable && (
      <DocPreview open={open} url={href} title={a.name} mime={a.mime} onClose={() => setOpen(false)} />
    )}
    </>
  )
}
