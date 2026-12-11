import { useCallback, useEffect, useRef, useState } from 'react'

/**
 * 观测元素尺寸。用于让 SVG 图表按「CSS 像素」绘制网格与文字：
 * 若沿用固定 viewBox 再缩放，窄屏上字号会被一起缩小到看不清。
 *
 * 返回的 ref 是回调式（可与其他 ref 共存），sizeRef 用于在
 * requestAnimationFrame / 事件回调里读到最新值而不引起重渲染。
 */
export function useElementSize<T extends Element>(fallback = { w: 800, h: 400 }) {
  const [el, setEl] = useState<T | null>(null)
  const [size, setSize] = useState(fallback)
  const sizeRef = useRef(fallback)

  useEffect(() => {
    if (!el) return
    sizeRef.current = fallback
    const apply = () => {
      const r = el.getBoundingClientRect()
      const w = Math.max(200, Math.round(r.width))
      const h = Math.max(120, Math.round(r.height))
      if (w === sizeRef.current.w && h === sizeRef.current.h) return
      sizeRef.current = { w, h }
      setSize({ w, h })
    }
    apply()
    if (typeof ResizeObserver === 'undefined') {
      window.addEventListener('resize', apply)
      return () => window.removeEventListener('resize', apply)
    }
    const ro = new ResizeObserver(apply)
    ro.observe(el)
    return () => ro.disconnect()
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [el])

  const ref = useCallback((node: T | null) => setEl(node), [])

  return { ref, size, sizeRef }
}
