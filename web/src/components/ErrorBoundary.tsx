import { Component, type ErrorInfo, type ReactNode } from 'react'

interface Props {
  children: ReactNode
  /** 出错时显示的标题，让用户知道是哪块挂了，而不是整屏黑。 */
  label?: string
}

interface State {
  error: Error | null
}

/**
 * 错误边界：任何渲染期异常都不能把整棵 React 树卸载成黑屏。
 * 之前「遗忘曲线」标签页因为 points 为 null 直接崩掉整个应用，就是缺了这层兜底。
 */
export class ErrorBoundary extends Component<Props, State> {
  state: State = { error: null }

  static getDerivedStateFromError(error: Error): State {
    return { error }
  }

  componentDidCatch(error: Error, info: ErrorInfo) {
    // 控制台留一份完整堆栈，方便排查
    console.error('[jarvis] 渲染异常', error, info.componentStack)
  }

  render() {
    const { error } = this.state
    if (!error) return this.props.children
    return (
      <div className="crash">
        <div className="crash-title">{this.props.label || '这块渲染出错了'}</div>
        <div className="crash-msg">{error.message || String(error)}</div>
        <div className="crash-actions">
          <button className="mini-btn" onClick={() => this.setState({ error: null })}>
            重试
          </button>
          <button className="mini-btn" onClick={() => window.location.reload()}>
            刷新页面
          </button>
        </div>
        <div className="crash-hint">
          数据没有丢，只是这块界面没能画出来。刷新后一般就恢复了。
        </div>
      </div>
    )
  }
}
