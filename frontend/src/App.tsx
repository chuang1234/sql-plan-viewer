import { useCallback, useEffect, useMemo, useState, type KeyboardEvent } from 'react'
import { api } from './api'
import AdvicePanel from './components/AdvicePanel'
import ConnectionPanel from './components/ConnectionPanel'
import PlanTree, { heatColor } from './components/PlanTree'
import SchemaTree from './components/SchemaTree'
import type { AdviceReport, ConnInfo, GuardReport, PlanNode, PlanResult } from './types'

function hottest(n: PlanNode): PlanNode {
  let best = n
  const walk = (x: PlanNode) => {
    if (x.costShare > best.costShare) best = x
    ;(x.children || []).forEach(walk)
  }
  walk(n)
  return best
}

function findById(n: PlanNode, id: string): PlanNode | null {
  if (n.id === id) return n
  for (const c of n.children || []) {
    const hit = findById(c, id)
    if (hit) return hit
  }
  return null
}

// 主题初始值：本地存过就听本地的，否则跟随系统。
function initialTheme(): 'dark' | 'light' {
  const saved = localStorage.getItem('planlens-theme')
  if (saved === 'light' || saved === 'dark') return saved
  return window.matchMedia && window.matchMedia('(prefers-color-scheme: light)').matches ? 'light' : 'dark'
}

function countNodes(n: PlanNode): number {
  return 1 + (n.children || []).reduce((acc, c) => acc + countNodes(c), 0)
}

// 秒级以内保留到 0.01，超过就换单位，避免满屏长数字。
function fmtMs(v: number): string {
  if (!v || v <= 0) return '-'
  if (v < 1) return `${v.toFixed(2)} ms`
  if (v < 1000) return `${v.toFixed(1)} ms`
  return `${(v / 1000).toFixed(2)} s`
}

// 偏差倍数说成人话。ratio = 实际 / 估算。
function ratioText(ratio: number): string {
  if (!ratio || ratio <= 0) return '无法比较'
  if (ratio >= 1) return `低估 ${ratio >= 10 ? ratio.toFixed(0) : ratio.toFixed(1)}×`
  return `高估 ${(1 / ratio).toFixed(0)}×`
}

function quoteIdent(info: ConnInfo | null, schema: string, table: string): string {
  if (!info) return table
  if (info.driver === 'mysql') return `\`${schema}\`.\`${table}\``
  if (info.driver === 'postgres') return `"${schema}"."${table}"`
  return `"${table}"`
}

export default function App() {
  const [info, setInfo] = useState<ConnInfo | null>(null)
  const [sql, setSql] = useState('')
  const [report, setReport] = useState<GuardReport | null>(null)
  const [result, setResult] = useState<PlanResult | null>(null)
  const [selected, setSelected] = useState<PlanNode | null>(null)
  const [error, setError] = useState('')
  const [running, setRunning] = useState(false)
  const [showRaw, setShowRaw] = useState(false)
  const [analyze, setAnalyze] = useState(false)
  const [advice, setAdvice] = useState<AdviceReport | null>(null)
  const [theme, setTheme] = useState<'dark' | 'light'>(initialTheme)

  useEffect(() => {
    document.documentElement.dataset.theme = theme
    localStorage.setItem('planlens-theme', theme)
  }, [theme])

  useEffect(() => {
    api
      .status()
      .then((i) => i && setInfo(i))
      .catch(() => undefined)
  }, [])

  // 输入时实时校验，让用户在按下执行前就知道会不会被拦
  useEffect(() => {
    if (!sql.trim()) {
      setReport(null)
      return
    }
    const timer = setTimeout(() => {
      api
        .checkSQL(sql)
        .then(setReport)
        .catch(() => undefined)
    }, 180)
    return () => clearTimeout(timer)
  }, [sql])

  const run = useCallback(async () => {
    if (!info) {
      setError('请先在左侧建立数据库连接')
      return
    }
    if (!sql.trim()) {
      setError('请输入要分析的查询语句')
      return
    }
    setRunning(true)
    setError('')
    try {
      const resp = await api.explain(sql, analyze)
      setReport(resp.report)
      if (resp.error) {
        setError(resp.error)
        setResult(null)
        setAdvice(null)
        setSelected(null)
      } else if (resp.result) {
        setResult(resp.result)
        setAdvice(resp.advice)
        setSelected(resp.result.root ? hottest(resp.result.root) : null)
      }
    } catch (e) {
      setError(typeof e === 'string' ? e : e instanceof Error ? e.message : '分析失败')
    } finally {
      setRunning(false)
    }
  }, [info, sql, analyze])

  const onPickTable = (schema: string, table: string) => {
    const ident = quoteIdent(info, schema, table)
    setSql(`SELECT *\nFROM ${ident}\nWHERE 1 = 1\nLIMIT 100`)
  }

  const onKeyDown = (e: KeyboardEvent<HTMLTextAreaElement>) => {
    if ((e.ctrlKey || e.metaKey) && e.key === 'Enter') {
      e.preventDefault()
      void run()
    }
  }

  const totalNodes = useMemo(() => (result?.root ? countNodes(result.root) : 0), [result])

  return (
    <div className="app">
      <aside className="sidebar">
        <div className="brand">
          <div className="logo">P</div>
          <div>
            <h1>PlanLens</h1>
            <p>SQL 执行计划分析器</p>
          </div>
          <div className="spacer" />
          <button
            className="theme-toggle"
            title={theme === 'dark' ? '切换到日间模式' : '切换到夜间模式'}
            onClick={() => setTheme((t) => (t === 'dark' ? 'light' : 'dark'))}
          >
            {theme === 'dark' ? '☀' : '☾'}
          </button>
        </div>

        <div className="sidebar-section">
          <div className="section-title">数据库连接</div>
          <ConnectionPanel
            info={info}
            onConnected={(i) => {
              setInfo(i)
              setResult(null)
              setSelected(null)
              setError('')
            }}
            onDisconnected={() => {
              setInfo(null)
              setResult(null)
              setAdvice(null)
              setSelected(null)
              setReport(null)
            }}
          />
        </div>

        <div className="sidebar-section grow">
          <div className="section-title">对象浏览器</div>
          <SchemaTree connected={!!info} active={info?.namespace} onPickTable={onPickTable} />
        </div>
      </aside>

      <main className="workspace">
        <section className="editor-card">
          <header className="editor-head">
            <span className="section-title">SQL 查询</span>
            {report && (
              <span className={`badge ${report.allowed ? 'badge-ok' : 'badge-danger'}`}>
                {report.allowed ? `只读校验通过 · ${report.statement}` : '已被拦截'}
              </span>
            )}
            <div className="spacer" />
            <label
              className={`analyze-switch ${analyze ? 'on' : ''}`}
              title={
                info?.analyzeNote ??
                '开启后改用 EXPLAIN ANALYZE：语句会被真实执行一次，从而拿到每个节点的实际行数与耗时。会话已锁定只读，写操作仍会被拦下。'
              }
            >
              <input
                type="checkbox"
                checked={analyze}
                onChange={(e) => setAnalyze(e.target.checked)}
              />
              <span className="switch-track">
                <span className="switch-thumb" />
              </span>
              <span className="switch-text">实测行数</span>
            </label>
            <button
              className="btn btn-ghost btn-sm"
              onClick={() => {
                setSql('')
                setResult(null)
                setAdvice(null)
                setSelected(null)
                setError('')
                setReport(null)
              }}
            >
              清空
            </button>
            <button className="btn btn-primary btn-sm" onClick={run} disabled={running}>
              {running ? (analyze ? '实测执行中…' : '分析中…') : analyze ? '实测执行' : '分析执行计划'}
              <span className="kbd-inline">Ctrl↵</span>
            </button>
          </header>

          {analyze && (
            <div className="analyze-banner">
              <span className="analyze-banner-icon">◉</span>
              <span>
                {info?.analyzeNote ? (
                  info.analyzeNote
                ) : (
                  <>
                    实测模式：会用 <code>EXPLAIN ANALYZE</code> 把这条查询<strong>真实执行一次</strong>
                    （只读会话仍锁死，写操作照样被拒）。查询本身慢的话，这里也会跟着等，超过 60 秒会中断。
                  </>
                )}
              </span>
            </div>
          )}

          <textarea
            className="sql-input"
            spellCheck={false}
            placeholder={'SELECT * FROM orders WHERE user_id = 1'}
            value={sql}
            onChange={(e) => setSql(e.target.value)}
            onKeyDown={onKeyDown}
          />

          <div className="guard-strip">
            {report?.checks?.map((c) => (
              <span key={c.label} className={`guard-chip ${c.ok ? 'ok' : 'bad'}`} title={c.detail}>
                {c.ok ? '✓' : '✕'} {c.label}
              </span>
            ))}
            {!report && <span className="hint">输入语句后自动进行只读校验</span>}
          </div>
        </section>

        {advice && result && (
          <AdvicePanel
            advice={advice}
            sql={sql}
            onLocate={(id) => {
              const n = result.root ? findById(result.root, id) : null
              if (n) setSelected(n)
            }}
          />
        )}

        <section className="plan-card">
          <header className="plan-head">
            <span className="section-title">执行计划</span>
            {result && (
              <>
                {result.driver === 'sqlite' ? (
                  <span className="summary-chip">结构视图 · SQLite 无成本模型</span>
                ) : (
                  <span className="summary-chip">
                    总成本 <b>{result.totalCost.toFixed(2)}</b>
                  </span>
                )}
                <span className="summary-chip">
                  节点 <b>{totalNodes}</b>
                </span>
                {result.analyzed ? (
                  <span className="summary-chip summary-chip-live">
                    实测执行 <b>{fmtMs(result.execMs || result.elapsedMs)}</b>
                  </span>
                ) : (
                  result.driver !== 'sqlite' && (
                    <span className="summary-chip">
                      耗时 <b>{result.elapsedMs} ms</b>
                    </span>
                  )
                )}
                {result.analyzed && <span className="badge badge-live">含实测数据</span>}
              </>
            )}
            <div className="spacer" />
            {result && (
              <button className="btn btn-ghost btn-sm" onClick={() => setShowRaw((v) => !v)}>
                {showRaw ? '返回可视化' : '查看原始计划'}
              </button>
            )}
          </header>

          {error && <div className="alert alert-error">{error}</div>}

          <div className="plan-main">
            <div className="plan-canvas">
              {showRaw && result ? (
                <pre className="raw-plan">{result.raw}</pre>
              ) : (
                <PlanTree
                  root={result?.root || null}
                  selectedId={selected?.id || ''}
                  onSelect={setSelected}
                />
              )}
            </div>

            <aside className="detail-panel">
              {selected ? (
                <NodeDetail node={selected} total={result?.totalCost || 0} showCost={result?.driver !== 'sqlite'} />
              ) : (
                <OverviewPanel report={report} result={result} connected={!!info} />
              )}
            </aside>
          </div>
        </section>
      </main>
    </div>
  )
}

function NodeDetail({ node, total, showCost }: { node: PlanNode; total: number; showCost: boolean }) {
  return (
    <div className="detail-inner">
      <div className="detail-head">
        <span className="kind-dot" style={{ background: heatColor(node.costShare) }} />
        <div>
          <div className="detail-title">{node.title}</div>
          {node.sub && <div className="detail-sub">{node.sub}</div>}
        </div>
      </div>

      <div className="stat-grid">
        {showCost && (
          <div>
            <span className="stat-label">成本占比</span>
            <span className="stat-value">{(node.costShare * 100).toFixed(1)}%</span>
          </div>
        )}
        {showCost && (
          <div>
            <span className="stat-label">自身成本</span>
            <span className="stat-value">{node.cost.toFixed(2)}</span>
          </div>
        )}
        <div>
          <span className="stat-label">估算行数</span>
          <span className="stat-value">{node.rows || '-'}</span>
        </div>
        {showCost && (
          <div>
            <span className="stat-label">全局成本</span>
            <span className="stat-value">{total.toFixed(2)}</span>
          </div>
        )}
      </div>

      {(node.flags || []).length > 0 && (
        <div className="detail-flags">
          {(node.flags || []).map((f) => (
            <span key={f} className="flag flag-neutral">
              {f}
            </span>
          ))}
        </div>
      )}

      {node.hasActual && <EstimatorCard node={node} />}

      <div className="kv-list">
        {(node.details || []).map((d) => (
          <div key={d.k} className="kv-row">
            <span className="kv-key">{d.k}</span>
            <span className="kv-val">{d.v}</span>
          </div>
        ))}
      </div>
    </div>
  )
}

// EstimatorCard 是"估算 vs 实际"的核心展示：
// 优化器猜会来多少行，实际来了多少行，差了多远。
function EstimatorCard({ node }: { node: PlanNode }) {
  const ratio = node.rowRatio
  const bad = ratio > 0 && (ratio >= 10 || ratio <= 0.1)
  const tone = bad ? 'bad' : ratio > 0 && (ratio >= 3 || ratio <= 0.33) ? 'warn' : 'ok'

  // 双条按对数刻度，否则 100 vs 100000 时短的那条完全看不见
  const scale = (v: number) => {
    if (v <= 0) return 0
    return Math.min(1, Math.log10(v + 1) / 6)
  }
  const estW = scale(node.estRows) * 100
  const actW = scale(node.actualRows) * 100

  return (
    <div className={`estimator ${tone}`}>
      <div className="estimator-head">
        <span className="estimator-title">估算 vs 实际</span>
        <span className={`estimator-verdict ${tone}`}>{ratioText(ratio)}</span>
      </div>

      <div className="estimator-bars">
        <div className="estimator-row">
          <span className="estimator-label">优化器估算</span>
          <span className="estimator-track">
            <span className="estimator-fill est" style={{ width: `${estW}%` }} />
          </span>
          <span className="estimator-num">{formatRowsShort(node.estRows)}</span>
        </div>
        <div className="estimator-row">
          <span className="estimator-label">实际产出</span>
          <span className="estimator-track">
            <span className={`estimator-fill act ${tone}`} style={{ width: `${actW}%` }} />
          </span>
          <span className="estimator-num strong">{formatRowsShort(node.actualRows)}</span>
        </div>
      </div>

      <div className="estimator-foot">
        <span>自身耗时 {fmtMs(node.actualMs)}</span>
        {node.loops > 1 && <span>循环 {node.loops} 次</span>}
      </div>

      {bad && ratio >= 10 && (
        <p className="estimator-hint">
          优化器严重低估：它以为只会扫出 {formatRowsShort(node.estRows)} 行，实际来了{' '}
          {formatRowsShort(node.actualRows)} 行。上级算的 Join 方式和内存都建立在这个错误基数上——
          补统计信息（ANALYZE）或改写条件通常是这里的解。
        </p>
      )}
      {bad && ratio <= 0.1 && (
        <p className="estimator-hint">
          优化器严重高估：它以为会有 {formatRowsShort(node.estRows)} 行，实际只有{' '}
          {formatRowsShort(node.actualRows)} 行。可能是统计信息过期，或条件之间的相关性没被识别。
        </p>
      )}
    </div>
  )
}

function formatRowsShort(v: number): string {
  if (!v || v <= 0) return '0'
  if (v >= 1e9) return `${(v / 1e9).toFixed(1)}B`
  if (v >= 1e6) return `${(v / 1e6).toFixed(1)}M`
  if (v >= 1e4) return `${(v / 1e3).toFixed(1)}K`
  if (v === Math.floor(v)) return String(v)
  return v.toFixed(1)
}

// AnalyzeSummary 放在概览面板顶部：一眼看清"这条查询到底跑了多久、哪里估得最离谱"。
function AnalyzeSummary({ result }: { result: PlanResult }) {
  const worst = useMemo(() => {
    let best: PlanNode | null = null
    let bestScore = 0
    const walk = (n: PlanNode) => {
      if (n.hasActual && n.estRows > 0 && n.actualRows > 0) {
        const score = Math.abs(Math.log10(n.actualRows / n.estRows))
        if (score > bestScore) {
          bestScore = score
          best = n
        }
      }
      ;(n.children || []).forEach(walk)
    }
    if (result.root) walk(result.root)
    return { node: best as PlanNode | null, score: bestScore }
  }, [result])

  const severe = worst.node && worst.score >= 1

  return (
    <>
      <div className="analyze-summary">
        <div className="analyze-summary-row">
          <span className="analyze-summary-label">真实执行耗时</span>
          <span className="analyze-summary-value">{fmtMs(result.execMs || result.elapsedMs)}</span>
        </div>
        {worst.node && (
          <div className="analyze-summary-row">
            <span className="analyze-summary-label">最大估算偏差</span>
            <span className={`analyze-summary-value ${severe ? 'bad' : ''}`}>
              {ratioText(worst.node.rowRatio)}
            </span>
          </div>
        )}
      </div>

      {severe && worst.node && (
        <div className="analyze-worst">
          <div className="analyze-worst-title">偏差最大的节点</div>
          <div className="analyze-worst-node">{worst.node.title}</div>
          <div className="analyze-worst-desc">
            估 {formatRowsShort(worst.node.estRows)} 行 → 实际{' '}
            {formatRowsShort(worst.node.actualRows)} 行
          </div>
        </div>
      )}
    </>
  )
}

function OverviewPanel({ report,
  result,
  connected,
}: {  report: GuardReport | null
  result: PlanResult | null
  connected: boolean
}) {
  return (
    <div className="detail-inner">
      <div className="detail-title">分析概览</div>

      {!connected && <p className="hint">尚未连接数据库。</p>}

      {result?.analyzed && <AnalyzeSummary result={result} />}

      {report && (
        <>
          <div className="detail-section-title">只读校验</div>
          <div className="check-list">
            {(report.checks || []).map((c) => (
              <div key={c.label} className={`check-row ${c.ok ? 'ok' : 'bad'}`}>
                <span className="check-mark">{c.ok ? '✓' : '✕'}</span>
                <div>
                  <div className="check-label">{c.label}</div>
                  <div className="check-detail">{c.detail}</div>
                </div>
              </div>
            ))}
          </div>
        </>
      )}

      {result?.notes && result.notes.length > 0 && (
        <>
          <div className="detail-section-title">说明</div>
          {result.notes.map((n) => (
            <p key={n} className="hint">
              {n}
            </p>
          ))}
        </>
      )}

      {!report && !result && (
        <p className="hint">
          点击左侧执行计划中的任意节点，这里会显示该节点的访问方式、索引使用、行数估算与成本拆解。
        </p>
      )}
    </div>
  )
}