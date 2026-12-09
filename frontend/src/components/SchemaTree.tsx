import { useEffect, useMemo, useRef, useState } from 'react'
import { createPortal } from 'react-dom'
import { api, formatBytes, formatCount } from '../api'
import type { Schema, Table, TableDetail } from '../types'

interface Props {
  connected: boolean
  /** 当前默认库 / 模式：不写库名的表名解析到这里 */
  active?: string
  onPickTable: (schema: string, table: string) => void
}

interface MenuState {
  x: number
  y: number
  schema: string
  table: string
}

export default function SchemaTree({ connected, active, onPickTable }: Props) {
  const [schemas, setSchemas] = useState<Schema[]>([])
  const [openSchemas, setOpenSchemas] = useState<Record<string, boolean>>({})
  const [tables, setTables] = useState<Record<string, Table[]>>({})
  const [openKey, setOpenKey] = useState('')
  const [detail, setDetail] = useState<TableDetail | null>(null)
  const [detailKey, setDetailKey] = useState('')
  const [filter, setFilter] = useState('')
  const [error, setError] = useState('')
  const [loading, setLoading] = useState(false)
  const [menu, setMenu] = useState<MenuState | null>(null)
  const [toast, setToast] = useState('')
  const toastTimer = useRef<number | undefined>(undefined)

  const flash = (msg: string) => {
    setToast(msg)
    window.clearTimeout(toastTimer.current)
    toastTimer.current = window.setTimeout(() => setToast(''), 1800)
  }

  useEffect(() => () => window.clearTimeout(toastTimer.current), [])

  useEffect(() => {
    if (!connected) {
      setSchemas([])
      setTables({})
      setOpenSchemas({})
      setDetail(null)
      setOpenKey('')
      setDetailKey('')
      return
    }
    let alive = true
    setLoading(true)
    api
      .schemas()
      .then((list) => {
        if (!alive) return
        setSchemas(list)
        // 单库时自动展开
        if (list.length === 1) {
          setOpenSchemas({ [list[0].name]: true })
          void loadTables(list[0].name)
        }
      })
      .catch((e) => alive && setError(String(e)))
      .finally(() => alive && setLoading(false))
    return () => {
      alive = false
    }
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [connected])

  useEffect(() => {
    if (!menu) return
    const onKey = (e: KeyboardEvent) => {
      if (e.key === 'Escape') setMenu(null)
    }
    window.addEventListener('keydown', onKey)
    return () => window.removeEventListener('keydown', onKey)
  }, [menu])

  const loadTables = async (schema: string) => {
    if (tables[schema]) return
    try {
      const list = await api.tables(schema)
      setTables((m) => ({ ...m, [schema]: list }))
    } catch (e) {
      setError(String(e))
    }
  }

  const toggleSchema = (name: string) => {
    const next = !openSchemas[name]
    setOpenSchemas((m) => ({ ...m, [name]: next }))
    if (next) void loadTables(name)
  }

  const toggleTable = async (schema: string, name: string) => {
    const key = `${schema}.${name}`
    if (openKey === key) {
      setOpenKey('')
      setDetailKey('')
      setDetail(null)
      return
    }
    setOpenKey(key)
    setDetail(null)
    setDetailKey('')
    try {
      const d = await api.tableDetail(schema, name)
      setDetail(d)
      setDetailKey(key)
    } catch (e) {
      setError(String(e))
    }
  }

  const copyInto = async (text: string, label: string) => {
    try {
      await api.copyText(text)
      flash(`已复制${label}`)
    } catch {
      // 兜底：Wails 运行时不可用时退回浏览器剪贴板
      try {
        await navigator.clipboard.writeText(text)
        flash(`已复制${label}`)
      } catch {
        flash('复制失败：剪贴板不可用')
      }
    }
  }

  const copyTableName = async (m: MenuState) => {
    setMenu(null)
    await copyInto(m.table, `表名 ${m.table}`)
  }

  const copyTableDDL = async (m: MenuState) => {
    setMenu(null)
    const key = `${m.schema}.${m.table}`
    let ddl = detailKey === key && detail ? detail.ddl : ''
    if (!ddl) {
      try {
        const d = await api.tableDetail(m.schema, m.table)
        ddl = d.ddl
      } catch (e) {
        setError(String(e))
      }
    }
    if (!ddl.trim()) {
      flash(`${m.table} 没有可用的建表语句`)
      return
    }
    await copyInto(ddl, ` ${m.table} 的表结构`)
  }

  const openMenu = (e: React.MouseEvent, schema: string, table: string) => {
    e.preventDefault()
    e.stopPropagation()
    const w = 320
    const h = 104
    setMenu({
      x: Math.min(e.clientX, window.innerWidth - w - 8),
      y: Math.min(e.clientY, window.innerHeight - h - 8),
      schema,
      table,
    })
  }

  const lowered = filter.trim().toLowerCase()
  const filtered = useMemo(() => {
    if (!lowered) return null
    const out: { schema: string; table: Table }[] = []
    Object.entries(tables).forEach(([schema, list]) => {
      list.forEach((t) => {
        if (t.name.toLowerCase().includes(lowered)) out.push({ schema, table: t })
      })
    })
    return out
  }, [lowered, tables])

  const renderRow = (schema: string, t: Table, showSchema: boolean) => {
    const key = `${schema}.${t.name}`
    const active = openKey === key
    return (
      <div key={key}>
        <div
          className={`table-row ${active ? 'active' : ''}`}
          title={`${schema}.${t.name}（右键可复制）`}
          onClick={() => void toggleTable(schema, t.name)}
          onContextMenu={(e) => openMenu(e, schema, t.name)}
        >
          <span className="table-icon">{t.type === 'VIEW' ? '◫' : '▦'}</span>
          <span className="table-name">{t.name}</span>
          {showSchema && <span className="table-schema">{schema}</span>}
          <span className="table-meta">
            {formatBytes(t.size) !== '-' ? formatBytes(t.size) : formatCount(t.rows)}
          </span>
          <button
            className="btn-icon"
            title="生成查询"
            onClick={(e) => {
              e.stopPropagation()
              onPickTable(schema, t.name)
            }}
          >
            ＋
          </button>
        </div>
        {active && detail && detailKey === key && <TableDetailView detail={detail} />}
      </div>
    )
  }

  if (!connected) {
    return (
      <div className="tree-empty">
        <p>连接数据库后，这里会显示库、表、列与索引。</p>
      </div>
    )
  }

  return (
    <>
      <div className="tree">
        <div className="tree-head">
          <input
            className="tree-filter"
            placeholder="搜索表名…"
            value={filter}
            onChange={(e) => setFilter(e.target.value)}
          />
        </div>

        {error && <div className="alert alert-error small">{error}</div>}
        {loading && <div className="tree-loading">读取中…</div>}

        <div className="tree-body" onScroll={() => menu && setMenu(null)}>
          {filtered ? (
            filtered.length === 0 ? (
              <div className="tree-empty small">
                <p>没有匹配的表</p>
              </div>
            ) : (
              filtered.map(({ schema, table }) => renderRow(schema, table, true))
            )
          ) : (
            schemas.map((sc) => (
              <div key={sc.name} className="schema-block">
                <div
                  className={`schema-row ${active === sc.name ? 'current' : ''}`}
                  title={
                    active === sc.name
                      ? `${sc.name} 是当前默认库，不写库名的表名会解析到这里`
                      : sc.name
                  }
                  onClick={() => toggleSchema(sc.name)}
                >
                  <span className={`caret ${openSchemas[sc.name] ? 'open' : ''}`}>▸</span>
                  <span className="schema-name">{sc.name}</span>
                  {active === sc.name && <span className="schema-current">当前</span>}
                  <span className="schema-count">{sc.tables}</span>
                </div>
                {openSchemas[sc.name] &&
                  (tables[sc.name] || []).map((t) => renderRow(sc.name, t, false))}
              </div>
            ))
          )}
        </div>
      </div>

      {menu &&
        createPortal(
          <div
            className="ctx-mask"
            onMouseDown={() => setMenu(null)}
            onContextMenu={(e) => {
              e.preventDefault()
              setMenu(null)
            }}
          >
            <div
              className="ctx-menu"
              style={{ left: menu.x, top: menu.y }}
              onMouseDown={(e) => e.stopPropagation()}
              onContextMenu={(e) => e.preventDefault()}
            >
              <div className="ctx-title">
                {menu.schema}.{menu.table}
              </div>
              <button onClick={() => void copyTableName(menu)}>复制表名</button>
              <button onClick={() => void copyTableDDL(menu)}>复制表结构</button>
            </div>
          </div>,
          document.body,
        )}

      {toast && createPortal(<div className="tree-toast">{toast}</div>, document.body)}
    </>
  )
}

function TableDetailView({ detail }: { detail: TableDetail }) {
  const [showDDL, setShowDDL] = useState(false)
  return (
    <div className="table-detail">
      <div className="detail-section-title">列（{detail.columns.length}）</div>
      <ul className="col-list">
        {detail.columns.map((c) => (
          <li key={c.name}>
            <span className="col-key">{c.key === 'PRI' ? 'PK' : ''}</span>
            <span className="col-name">{c.name}</span>
            <span className="col-type">{c.type}</span>
          </li>
        ))}
      </ul>

      {detail.indexes.length > 0 && (
        <>
          <div className="detail-section-title">索引（{detail.indexes.length}）</div>
          <ul className="idx-list">
            {detail.indexes.map((ix) => (
              <li key={ix.name}>
                <span className={ix.unique ? 'idx-unique' : 'idx-normal'}>
                  {ix.unique ? 'UNIQUE' : 'INDEX'}
                </span>
                <span className="idx-name">{ix.name}</span>
                <span className="idx-cols">({ix.columns.join(', ')})</span>
              </li>
            ))}
          </ul>
        </>
      )}

      {detail.ddl && (
        <>
          <button className="link-btn" onClick={() => setShowDDL((v) => !v)}>
            {showDDL ? '收起建表语句' : '查看建表语句'}
          </button>
          {showDDL && <pre className="ddl-block">{detail.ddl}</pre>}
        </>
      )}
    </div>
  )
}
