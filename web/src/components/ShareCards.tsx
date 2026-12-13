import { useState } from 'react'
import { Image, message } from 'antd'
import {
  FileImageOutlined,
  AudioOutlined,
  VideoCameraOutlined,
  FileOutlined,
  LinkOutlined,
  GlobalOutlined,
  DownloadOutlined,
  EyeOutlined,
} from '@ant-design/icons'
import type { Share } from '../types'
import { fmtSize } from './AttachmentView'
import AudioPlayer from './AudioPlayer'
import DocPreview, { canPreview, docIcon, docKindOf, kindFromPreview } from './DocPreview'

// 贾维斯主动分享给我的资源卡片。
//
// 和附件区正好相反：附件是「我给它的」，这里是「它给我的」。
// 视觉上做成独立的卡片（而不是气泡内文字），因为资源本身就是主角。

function hostOf(url: string) {
  try {
    return new URL(url, window.location.origin).host
  } catch {
    return ''
  }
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

/**
 * 把 MIME 折成卡片上能读的短标签。
 *
 * 直接显示 `application/vnd.openxmlformats-officedocument.spreadsheetml.sheet`
 * 在手机上会占掉半张卡片，把「下载」挤到第二行并与它重叠。
 * 用户真正关心的是「这是什么」，不是完整媒体类型；
 * 完整值仍保留在 title 属性里，鼠标悬停 / 长按可看。
 */
const MIME_LABEL: Record<string, string> = {
  'application/pdf': 'PDF',
  'application/json': 'JSON',
  'application/zip': 'ZIP',
  'application/xml': 'XML',
  'application/msword': 'Word',
  'application/vnd.ms-excel': 'Excel',
  'application/vnd.openxmlformats-officedocument.wordprocessingml.document': 'Word',
  'application/vnd.openxmlformats-officedocument.spreadsheetml.sheet': 'Excel',
  'application/vnd.openxmlformats-officedocument.presentationml.presentation': 'PPT',
  'application/vnd.oasis.opendocument.spreadsheet': '表格',
  'text/html': 'HTML',
  'text/css': 'CSS',
  'text/javascript': 'JS',
  'text/plain': '文本',
  'text/csv': 'CSV',
  'text/tab-separated-values': 'TSV',
  'text/markdown': 'Markdown',
  'image/svg+xml': 'SVG',
}

function shortMime(mime?: string): string {
  if (!mime) return ''
  const key = mime.toLowerCase().split(';')[0].trim()
  if (MIME_LABEL[key]) return MIME_LABEL[key]
  // image/png → PNG（短类型直接取子类型大写）
  const slash = key.indexOf('/')
  if (slash > 0) {
    const sub = key.slice(slash + 1)
    if (sub.length <= 8) return sub.toUpperCase()
  }
  return key.slice(0, 16)
}

/** 是否是可以直接内联预览的图片资源。 */
function isImage(s: Share) {
  return s.kind === 'image'
}

/** 分享卡片列表：一条消息里可能分享多个资源。 */
export default function ShareCards({ items }: { items: Share[] }) {
  if (!items || items.length === 0) return null
  return (
    <div className="share-cards">
      {items.map((s, i) => (
        <ShareCard key={s.url + i} s={s} />
      ))}
    </div>
  )
}

function ShareCard({ s }: { s: Share }) {
  // 图片：直接给缩略图 + antd 预览（和用户附件同一套体验）。
  if (isImage(s)) {
    return (
      <div className="share-card share-card-img">
        <Image
          src={s.url}
          alt={s.title}
          width={168}
          height={120}
          style={{ objectFit: 'cover', borderRadius: 9, cursor: 'zoom-in' }}
          preview={{ mask: '查看' }}
        />
        <div className="share-body">
          <div className="share-title">{s.title}</div>
          {s.note && <div className="share-note">{s.note}</div>}
          <div className="share-meta">
            <span className="share-kind">
              <FileImageOutlined /> 图片
            </span>
            {s.size ? <span>{fmtSize(s.size)}</span> : null}
            <a
              className="share-action"
              href={s.url}
              download={s.title}
              onClick={(e) => {
                e.stopPropagation()
              }}
            >
              <DownloadOutlined /> 保存
            </a>
          </div>
        </div>
      </div>
    )
  }

  // 网页链接：显示站点 + 标题，点开新标签。
  if (s.kind === 'link') {
    const host = s.site || hostOf(s.url)
    return (
      <a className="share-card share-card-link" href={s.url} target="_blank" rel="noreferrer noopener">
        <div className="share-icon share-icon-link">
          {host ? <GlobalOutlined /> : <LinkOutlined />}
        </div>
        <div className="share-body">
          <div className="share-title">{s.title}</div>
          {s.note && <div className="share-note">{s.note}</div>}
          <div className="share-meta">
            <span className="share-kind">
              <LinkOutlined /> 网页
            </span>
            {host && <span className="share-site">{host}</span>}
          </div>
        </div>
      </a>
    )
  }

  // 音频：标题在上、播放器铺满整行。
  // 窄条的原生 audio 控件放不下标题与进度，实测挤成一团；
  // 竖排之后进度条能拉满卡片宽度，一眼看清播到哪了。
  if (s.kind === 'audio') {
    return (
      <div className="share-card share-card-audio">
        <div className="share-audio-head">
          <div className="share-icon share-icon-audio">
            <AudioOutlined />
          </div>
          <div className="share-body">
            <div className="share-title">{s.title}</div>
            {s.note && <div className="share-note">{s.note}</div>}
          </div>
        </div>
        <AudioPlayer src={s.url} title={s.title} />
        <div className="share-meta">
          <span className="share-kind">
            <AudioOutlined /> 音频
          </span>
          {s.size ? <span>{fmtSize(s.size)}</span> : null}
          {s.mime && (
              <span className="share-mime" title={s.mime}>
                {shortMime(s.mime)}
              </span>
            )}
          <a
            className="share-action"
            href={s.url}
            download={s.title}
            onClick={(e) => e.stopPropagation()}
          >
            <DownloadOutlined /> 保存
          </a>
        </div>
      </div>
    )
  }

  // 视频：能内嵌播放器就直接放一个，省一次跳转。
  if (s.kind === 'video') {
    return (
      <div className="share-card share-card-media">
        <div className="share-media">
          <video src={s.url} controls preload="metadata" playsInline />
        </div>
        <div className="share-body">
          <div className="share-title">{s.title}</div>
          {s.note && <div className="share-note">{s.note}</div>}
          <div className="share-meta">
            <span className="share-kind">
              <VideoCameraOutlined /> 视频
            </span>
            {s.size ? <span>{fmtSize(s.size)}</span> : null}
            <a
              className="share-action"
              href={s.url}
              download={s.title}
              onClick={(e) => e.stopPropagation()}
            >
              <DownloadOutlined /> 保存
            </a>
          </div>
        </div>
      </div>
    )
  }

  // PDF / Word / HTML / 文本：卡片上给一个「预览」入口，弹窗里看，不必下载。
  // docx 由 mammoth 在浏览器内解析，文件不出本机。
  if (canPreview(s.mime, s.title, s.preview) || canPreview(s.mime, s.url, s.preview)) {
    return <DocCard s={s} />
  }

  // 其它文件：给一张可下载的卡片。
  return (
    <div
      className="share-card share-card-file"
      role="button"
      tabIndex={0}
      onClick={() => {
        if (!s.url) {
          message.info('这个资源没有可访问的地址')
          return
        }
        download(s.url, s.title)
      }}
      onKeyDown={(e) => {
        if (e.key === 'Enter' || e.key === ' ') {
          e.preventDefault()
          download(s.url, s.title)
        }
      }}
    >
      <div className="share-icon share-icon-file">
        <FileOutlined />
      </div>
      <div className="share-body">
        <div className="share-title">{s.title}</div>
        {s.note && <div className="share-note">{s.note}</div>}
        <div className="share-meta">
          <span className="share-kind">
            <FileOutlined /> 文件
          </span>
          {s.size ? <span>{fmtSize(s.size)}</span> : null}
          {s.mime && (
              <span className="share-mime" title={s.mime}>
                {shortMime(s.mime)}
              </span>
            )}
          <span className="share-action">
            <DownloadOutlined /> 下载
          </span>
        </div>
      </div>
    </div>
  )
}


/** 可预览文档的卡片（PDF / Word / HTML / 文本）。 */
function DocCard({ s }: { s: Share }) {
  const [open, setOpen] = useState(false)
  // 卡片上的图标也跟着模型指定的格式走，否则「明明能预览成表格」的
  // .txt 仍显示成一个文本图标，用户不会想到点开。
  const kind = kindFromPreview(s.preview) ?? docKindOf(s.mime, s.title || s.url)
  return (
    <>
      <div
        className="share-card share-card-file"
        role="button"
        tabIndex={0}
        onClick={() => setOpen(true)}
        onKeyDown={(e) => {
          if (e.key === 'Enter' || e.key === ' ') {
            e.preventDefault()
            setOpen(true)
          }
        }}
      >
        <div className="share-icon share-icon-file">{docIcon(kind)}</div>
        <div className="share-body">
          <div className="share-title">{s.title}</div>
          {s.note && <div className="share-note">{s.note}</div>}
          <div className="share-meta">
            <span className="share-kind">
              <EyeOutlined /> 点开预览
            </span>
            {s.size ? <span>{fmtSize(s.size)}</span> : null}
            {s.mime && (
              <span className="share-mime" title={s.mime}>
                {shortMime(s.mime)}
              </span>
            )}
            <a
              className="share-action"
              href={s.url}
              download={s.title}
              onClick={(e) => e.stopPropagation()}
            >
              <DownloadOutlined /> 下载
            </a>
          </div>
        </div>
      </div>
      <DocPreview
        open={open}
        url={s.url}
        title={s.title}
        mime={s.mime}
        preview={s.preview}
        onClose={() => setOpen(false)}
      />
    </>
  )
}
