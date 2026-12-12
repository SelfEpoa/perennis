import { useMemo } from 'react'

// 各种「文本类」内容的渲染器：表格 / CSV / TSV / JSON / 代码 / Markdown / 纯文本。
//
// 为什么单独拆一个文件：这些渲染器都很短，但每个都有自己的坑
// （分隔符推断、超大表截断、JSON 循环引用、代码行号对齐），
// 混在 DocPreview 的弹窗逻辑里会看不清边界。
//
// 统一约定：**不渲染原始 HTML**。Markdown 走 react-markdown（它默认会把
// HTML 当文本，不会执行），其余走纯文本节点。

/** 分隔符。 */
export type Delimiter = ',' | '\t' | ';' | '|'

/**
 * 猜分隔符。
 *
 * 只看前 20 行：统计每种候选分隔符在这些行里出现次数的**一致性**
 * （每行出现次数相同且 >0 才算），取一致性最高、且列数最少的。
 * 为什么要一致性而不是「总出现次数最多」：CSV 里逗号多，但如果某几行
 * 多出来一串逗号（比如备注里写了「a,b,c」），总次数法就会选错分隔符，
 * 整张表错位。
 */
export function detectDelimiter(text: string): Delimiter | null {
  const lines = text.split(/\r?\n/).filter((l) => l.trim() !== '').slice(0, 20)
  if (lines.length === 0) return null
  const cands: Delimiter[] = [',', '\t', ';', '|']
  let best: { d: Delimiter; cols: number; score: number } | null = null
  for (const d of cands) {
    // 引号内的分隔符不算：手写 CSV 里 "a,b" 是一个字段。
    const counts = lines.map((l) => countOutsideQuotes(l, d))
    if (counts.every((c) => c === 0)) continue
    const first = counts[0]
    const same = counts.filter((c) => c === first).length / counts.length
    const score = same * 100 - Math.abs(first - 1)
    if (!best || score > best.score) best = { d, cols: first + 1, score }
  }
  return best ? best.d : null
}

/** 统计一行里、引号之外出现的分隔符个数。 */
function countOutsideQuotes(line: string, d: string): number {
  let inQ = false
  let n = 0
  for (let i = 0; i < line.length; i++) {
    const ch = line[i]
    if (ch === '"') {
      // CSV 的转义写法是 ""，跳过下一个引号
      if (inQ && line[i + 1] === '"') {
        i++
        continue
      }
      inQ = !inQ
      continue
    }
    if (!inQ && ch === d) n++
  }
  return n
}

/**
 * 解析分隔文本为二维数组（RFC4180 风格：双引号包裹、"" 转义、字段内可含换行）。
 *
 * 手写而不是 split：`"北京, 朝阳"` 这种带引号的字段 split 完就错位了，
 * 而分享出来的 CSV 里这种字段极常见（地址、备注、含逗号的名字）。
 */
export function parseDelimited(text: string, d: string, maxRows = 2000): string[][] {
  const rows: string[][] = []
  let row: string[] = []
  let field = ''
  let inQ = false
  let i = 0
  const pushField = () => {
    row.push(field)
    field = ''
  }
  const pushRow = () => {
    pushField()
    // 全空行（一个字段且为空）直接丢，否则表格末尾会多出几十行空白
    if (!(row.length === 1 && row[0] === '')) rows.push(row)
    row = []
  }
  while (i < text.length) {
    const ch = text[i]
    if (inQ) {
      if (ch === '"') {
        if (text[i + 1] === '"') {
          field += '"'
          i += 2
          continue
        }
        inQ = false
        i++
        continue
      }
      field += ch
      i++
      continue
    }
    if (ch === '"' && field === '') {
      inQ = true
      i++
      continue
    }
    if (ch === d) {
      pushField()
      i++
      continue
    }
    if (ch === '\r') {
      i++
      continue
    }
    if (ch === '\n') {
      pushRow()
      if (rows.length >= maxRows) return rows
      i++
      continue
    }
    field += ch
    i++
  }
  if (field !== '' || row.length > 0) pushRow()
  return rows
}

/** 去掉 UTF-8 BOM。Excel 导出的 CSV 几乎都带，不去掉第一列表头会显示成 ﻿名称。 */
export function stripBOM(s: string) {
  return s.charCodeAt(0) === 0xfeff ? s.slice(1) : s
}

interface TableProps {
  rows: string[][]
  /** 最多显示多少行，超出提示「已截断」 */
  maxRows?: number
}

/**
 * 表格渲染。
 *
 * 关键取舍：
 *   - 第一行当表头（导出文件几乎都有表头，没有的话看起来也只是「加粗的第一行」，可接受）；
 *   - 列宽用 max-width + ellipsis，不让某一列的长文本把整张表撑到屏幕外；
 *   - 行号常显：看数据时「第几行有问题」比「这一行好看」重要得多。
 */
export function TableView({ rows, maxRows = 500 }: TableProps) {
  const shown = rows.slice(0, maxRows)
  const cols = shown.reduce((m, r) => Math.max(m, r.length), 0)
  if (cols === 0) return <div className="doc-empty">这个文件里没有可显示的表格内容</div>
  const head = shown[0]
  const body = shown.slice(1)
  return (
    <div className="doc-table-wrap">
      <table className="doc-table">
        <thead>
          <tr>
            <th className="doc-table-idx" />
            {Array.from({ length: cols }, (_, c) => (
              <th key={c}>{head[c] ?? ''}</th>
            ))}
          </tr>
        </thead>
        <tbody>
          {body.map((r, i) => (
            <tr key={i}>
              <td className="doc-table-idx">{i + 1}</td>
              {Array.from({ length: cols }, (_, c) => (
                <td key={c}>{r[c] ?? ''}</td>
              ))}
            </tr>
          ))}
        </tbody>
      </table>
      {rows.length > maxRows && (
        <div className="doc-table-more">
          共 {rows.length} 行，只显示前 {maxRows} 行（下载后用表格软件打开看全部）
        </div>
      )}
    </div>
  )
}

/**
 * JSON 渲染。
 *
 * 先尝试格式化，失败就退回原文——用户分享的可能是一段「看起来像 JSON」
 * 的日志（行尾多一个逗号），那时格式化会抛错，但内容本身仍然值得看。
 */
export function JsonView({ text }: { text: string }) {
  const pretty = useMemo(() => {
    try {
      return { ok: true as const, v: JSON.stringify(JSON.parse(text), null, 2) }
    } catch (e) {
      return { ok: false as const, v: String(e) }
    }
  }, [text])
  if (!pretty.ok) {
    return (
      <div className="doc-fallback">
        <div className="doc-fallback-note">这不是合法的 JSON（{pretty.v}），按原文显示：</div>
        <pre className="doc-code">{text}</pre>
      </div>
    )
  }
  return <pre className="doc-code">{pretty.v}</pre>
}

/**
 * 代码渲染：带行号。
 *
 * 不做语法高亮——那要再引一个 200KB+ 的库，而分享代码的场合
 * 「行号 + 等宽 + 横向滚动」已经足够看清结构。
 */
export function CodeView({ text }: { text: string }) {
  const lines = useMemo(() => text.split(/\r?\n/), [text])
  return (
    <div className="doc-code-wrap">
      <pre className="doc-code doc-code-numbered">
        {lines.map((l, i) => (
          <div className="doc-code-line" key={i}>
            <span className="doc-code-gutter">{i + 1}</span>
            <span className="doc-code-text">{l || ' '}</span>
          </div>
        ))}
      </pre>
    </div>
  )
}

/** 文本是否像表格（分隔符一致、至少两列）。 */
export function looksLikeTable(text: string): { ok: boolean; delim: Delimiter | null } {
  const d = detectDelimiter(text)
  if (!d) return { ok: false, delim: null }
  const rows = parseDelimited(text.split(/\r?\n/).slice(0, 10).join('\n'), d, 10)
  return { ok: rows.length >= 2 && rows[0].length >= 2, delim: d }
}
