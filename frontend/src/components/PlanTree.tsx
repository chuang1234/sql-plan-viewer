import { useMemo, useState } from 'react'
import type { PlanNode } from '../types'

interface Props {
  root: PlanNode | null
  selectedId: string
  onSelect: (node: PlanNode) => void
  collapsible?: boolean
}

export function heatColor(share: number): string {
  if (share <= 0) return 'var(--heat-zero)'
  const clamped = Math.min(1, Math.max(0, share))
  const hue = 205 - clamped * 205
  return `hsl(${hue.toFixed(0)}, 85%, 55%)`
}

// 偏差色：低估（实际远多于估算）用红，高估用橙，接近准用绿。
function biasColor(ratio: number): string {
  if (!ratio || ratio <= 0) return 'var(--muted-2)'
  if (ratio >= 10 || ratio <= 0.1) return 'var(--heat-bad)'
  if (ratio >= 3 || ratio <= 0.33) return 'var(--heat-warn)'
  return 'var(--heat-ok)'
}

function shortRows(v: number): string {
  if (!v || v <= 0) return '0'
  if (v >= 1e9) return `${(v / 1e9).toFixed(1)}B`
  if (v >= 1e6) return `${(v / 1e6).toFixed(1)}M`
  if (v >= 1e4) return `${(v / 1e3).toFixed(1)}K`
  return v === Math.floor(v) ? String(v) : v.toFixed(1)
}

// 对数刻度：100 和 100000 放在同一根条上，短的那根才不至于完全消失。
function logScale(v: number): number {
  if (v <= 0) return 0
  return Math.min(1, Math.log10(v + 1) / 6)
}

function fmtMsShort(v: number): string {
  if (!v || v <= 0) return '0 ms'
  if (v < 1) return `${v.toFixed(2)} ms`
  if (v < 1000) return `${v.toFixed(1)} ms`
  return `${(v / 1000).toFixed(2)} s`
}

function flagTone(flag: string): string {
  if (
    flag.includes('全表扫描') ||
    flag.includes('磁盘排序') ||
    flag.includes('估算偏差') ||
    flag.includes('溢出')
  ) {
    return 'flag-danger'
  }
  if (
    flag.includes('文件排序') ||
    flag.includes('临时表') ||
    flag.includes('过滤率低') ||
    flag.includes('扫描量大') ||
    flag.includes('过滤掉')
  ) {
    return 'flag-warn'
  }
  if (flag.includes('覆盖索引') || flag.includes('仅索引')) {
    return 'flag-ok'
  }
  return 'flag-neutral'
}

export default function PlanTree({ root, selectedId, onSelect }: Props) {
  const [collapsed, setCollapsed] = useState<Record<string, boolean>>({})

  const stats = useMemo(() => {
    let count = 0
    let hottest: PlanNode | null = null
    let worstBias: PlanNode | null = null
    let worstScore = 0
    const walk = (n: PlanNode) => {
      count++
      if (!hottest || n.costShare > hottest.costShare) hottest = n
      if (n.hasActual && n.estRows > 0 && n.actualRows > 0) {
        const score = Math.abs(Math.log10(n.actualRows / n.estRows))
        if (score > worstScore) {
          worstScore = score
          worstBias = n
        }
      }
      ;(n.children || []).forEach(walk)
    }
    if (root) walk(root)
    return {
      count,
      hottest: hottest as PlanNode | null,
      worstBias: worstBias as PlanNode | null,
      worstScore,
    }
  }, [root])

  if (!root) {
    return (
      <div className="plan-empty">
        <div className="empty-icon">◱</div>
        <p>输入一条 SELECT 查询，按 <kbd>Ctrl</kbd> + <kbd>Enter</kbd> 查看执行计划</p>
      </div>
    )
  }

  const toggle = (id: string) => setCollapsed((m) => ({ ...m, [id]: !m[id] }))

  const collapseAll = () => {
    const next: Record<string, boolean> = {}
    const walk = (n: PlanNode) => {
      if ((n.children || []).length > 0) next[n.id] = true
      ;(n.children || []).forEach(walk)
    }
    walk(root)
    setCollapsed(next)
  }

  return (
    <div className="plan-tree">
      <div className="plan-toolbar">
        <span className="tree-count">{stats.count} 个节点</span>
        <button className="btn btn-ghost btn-xs" onClick={() => setCollapsed({})}>
          全部展开
        </button>
        <button className="btn btn-ghost btn-xs" onClick={collapseAll}>
          全部折叠
        </button>
        {stats.hottest && (
          <button
            className="btn btn-ghost btn-xs"
            onClick={() => onSelect(stats.hottest as PlanNode)}
          >
            定位最贵节点
          </button>
        )}
        {stats.worstBias && stats.worstScore >= 1 && (
          <button
            className="btn btn-ghost btn-xs btn-bias"
            onClick={() => onSelect(stats.worstBias as PlanNode)}
          >
            定位最大偏差
          </button>
        )}
      </div>

      <div className="plan-rows">
        <NodeRow
          node={root}
          selectedId={selectedId}
          collapsed={collapsed}
          onToggle={toggle}
          onSelect={onSelect}
        />
      </div>
    </div>
  )
}

interface RowProps {
  node: PlanNode
  selectedId: string
  collapsed: Record<string, boolean>
  onToggle: (id: string) => void
  onSelect: (n: PlanNode) => void
}

function NodeRow({ node, selectedId, collapsed, onToggle, onSelect }: RowProps) {
  const children = node.children || []
  const hasChildren = children.length > 0
  const isCollapsed = !!collapsed[node.id]
  const pct = Math.max(0, Math.min(1, node.costShare))
  const heat = heatColor(node.costShare)

  return (
    <div className="node-block">
      <div
        className={`plan-row kind-${node.kind} ${selectedId === node.id ? 'selected' : ''}`}
        style={{ paddingLeft: 8 + node.depth * 20 }}
        onClick={() => onSelect(node)}
      >
        <span
          className={`caret ${hasChildren ? '' : 'placeholder'} ${isCollapsed ? '' : 'open'}`}
          onClick={(e) => {
            e.stopPropagation()
            if (hasChildren) onToggle(node.id)
          }}
        >
          ▸
        </span>

        <span className="kind-dot" style={{ background: heat }} />

        <span className="node-title">{node.title}</span>
        {node.sub && <span className="node-sub">{node.sub}</span>}
        {node.seq > 0 && <span className="seq-badge">#{node.seq}</span>}

        <span className="node-flags">
          {(node.flags || []).map((f) => (
            <span key={f} className={`flag ${flagTone(f)}`}>
              {f}
            </span>
          ))}
        </span>

        {node.hasActual ? (
          <span
            className="node-dual"
            title={`优化器估算 ${shortRows(node.estRows)} 行，实际产出 ${shortRows(
              node.actualRows,
            )} 行${node.loops > 1 ? `，循环 ${node.loops} 次` : ''}，自身耗时 ${fmtMsShort(
              node.actualMs,
            )}`}
          >
            <span className="dual-bars">
              <span
                className="dual-bar est"
                style={{ width: `${logScale(node.estRows) * 100}%` }}
              />
              <span
                className="dual-bar act"
                style={{
                  width: `${logScale(node.actualRows) * 100}%`,
                  background: biasColor(node.rowRatio),
                }}
              />
            </span>
            <span className="dual-text">
              <span className="est">{shortRows(node.estRows)}</span>
              <span className="arrow">→</span>
              <span className="act" style={{ color: biasColor(node.rowRatio) }}>
                {shortRows(node.actualRows)}
              </span>
            </span>
          </span>
        ) : (
          <span className="node-rows">{node.rows !== '-' ? `${node.rows} 行` : ''}</span>
        )}

        <span className="cost-meter">
          <span className="cost-bar" style={{ width: `${pct * 100}%`, background: heat }} />
        </span>
        <span className="cost-pct" style={{ color: pct > 0.1 ? heat : 'var(--muted)' }}>
          {node.costShare > 0 ? `${(node.costShare * 100).toFixed(1)}%` : ''}
        </span>
      </div>

      {hasChildren && !isCollapsed && (
        <div className="plan-children">
          {children.map((c) => (
            <NodeRow
              key={c.id}
              node={c}
              selectedId={selectedId}
              collapsed={collapsed}
              onToggle={onToggle}
              onSelect={onSelect}
            />
          ))}
        </div>
      )}
    </div>
  )
}