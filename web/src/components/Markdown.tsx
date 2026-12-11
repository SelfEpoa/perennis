import { memo, useState } from 'react'
import ReactMarkdown from 'react-markdown'
import remarkGfm from 'remark-gfm'
import { CheckOutlined, CopyOutlined } from '@ant-design/icons'

/**
 * 轻量 Markdown 渲染：它说的是人话，但代码、列表、表格该有的排版都得有。
 * 不引第三方高亮库——伤包体，用等宽字体 + 边框就够看了。
 */
function CodeBlock({ lang, text }: { lang: string; text: string }) {
  const [copied, setCopied] = useState(false)
  return (
    <div className="code-block">
      <div className="code-head">
        <span>{lang || 'text'}</span>
        <button
          className="code-copy"
          onClick={() => {
            navigator.clipboard?.writeText(text).then(
              () => {
                setCopied(true)
                setTimeout(() => setCopied(false), 1400)
              },
              () => {},
            )
          }}
        >
          {copied ? <CheckOutlined /> : <CopyOutlined />}
          {copied ? '已复制' : '复制'}
        </button>
      </div>
      <pre>
        <code>{text}</code>
      </pre>
    </div>
  )
}

export const Markdown = memo(function Markdown({ text }: { text: string }) {
  return (
    <div className="md">
      <ReactMarkdown
        remarkPlugins={[remarkGfm]}
        components={{
          // 代码块：语言名 + 复制按钮；行内代码保持轻量
          code({ className, children, ...props }) {
            const raw = String(children ?? '')
            const isBlock = /language-/.test(className || '') || raw.includes('\n')
            if (!isBlock) {
              return (
                <code className="md-inline-code" {...props}>
                  {children}
                </code>
              )
            }
            const lang = (className || '').replace('language-', '')
            return <CodeBlock lang={lang} text={raw.replace(/\n$/, '')} />
          },
          // 链接一律新窗口打开，避免把 SPA 顶掉
          a({ children, href }) {
            return (
              <a href={href} target="_blank" rel="noreferrer noopener">
                {children}
              </a>
            )
          },
          table({ children }) {
            return (
              <div className="md-table-wrap">
                <table>{children}</table>
              </div>
            )
          },
        }}
      >
        {text}
      </ReactMarkdown>
    </div>
  )
})
