import { useEffect, useMemo, useState } from 'react'
import { api } from '../api'
import type { ConnConfig, ConnInfo, Driver, Schema } from '../types'

interface Props {
  info: ConnInfo | null
  onConnected: (info: ConnInfo) => void
  onDisconnected: () => void
}

const DRIVERS: { id: Driver; label: string; port: number }[] = [
  { id: 'mysql', label: 'MySQL', port: 3306 },
  { id: 'postgres', label: 'PostgreSQL', port: 5432 },
  { id: 'sqlite', label: 'SQLite', port: 0 },
]

const STORAGE_KEY = 'planlens.connection'

function loadSaved(): ConnConfig {
  const fallback: ConnConfig = {
    driver: 'mysql',
    host: '127.0.0.1',
    port: 3306,
    user: 'root',
    password: '',
    database: '',
    file: '',
  }
  try {
    const raw = localStorage.getItem(STORAGE_KEY)
    if (!raw) return fallback
    const saved = JSON.parse(raw) as Partial<ConnConfig>
    return { ...fallback, ...saved, password: '' }
  } catch {
    return fallback
  }
}

export default function ConnectionPanel({ info, onConnected, onDisconnected }: Props) {
  const [cfg, setCfg] = useState<ConnConfig>(loadSaved)
  const [loading, setLoading] = useState(false)
  const [error, setError] = useState('')
  const [editing, setEditing] = useState(true)
  const [namespaces, setNamespaces] = useState<Schema[]>([])
  const [switching, setSwitching] = useState(false)
  const [nsError, setNsError] = useState('')

  useEffect(() => {
    if (info) setEditing(false)
  }, [info])

  // 连上之后拉一次库/模式列表，给"当前库"下拉用
  useEffect(() => {
    if (!info || info.driver === 'sqlite') {
      setNamespaces([])
      return
    }
    let alive = true
    api
      .schemas()
      .then((list) => alive && setNamespaces(list))
      .catch(() => undefined)
    return () => {
      alive = false
    }
  }, [info?.endpoint, info?.driver, info?.namespace])

  const namespace = info?.namespace || info?.database || ''
  const nsLabel = info?.driver === 'postgres' ? '默认模式' : '当前库'
  const options = useMemo(() => {
    const names = namespaces.map((s) => s.name)
    return names.includes(namespace) ? names : [namespace, ...names].filter(Boolean)
  }, [namespaces, namespace])

  const switchNamespace = async (name: string) => {
    if (!info || !name || name === namespace) return
    setSwitching(true)
    setNsError('')
    try {
      const next = await api.useDatabase(name)
      onConnected(next)
    } catch (e) {
      setNsError(typeof e === 'string' ? e : e instanceof Error ? e.message : '切换失败')
    } finally {
      setSwitching(false)
    }
  }

  const update = (patch: Partial<ConnConfig>) => setCfg((c) => ({ ...c, ...patch }))

  const switchDriver = (d: Driver) => {
    const meta = DRIVERS.find((x) => x.id === d)
    update({ driver: d, port: meta ? meta.port : 0 })
    setError('')
  }

  const submit = async () => {
    setLoading(true)
    setError('')
    try {
      const payload: ConnConfig = { ...cfg }
      if (payload.driver !== 'sqlite') payload.file = ''
      const result = await api.connect(payload)
      const { password, ...safe } = cfg
      void password
      localStorage.setItem(STORAGE_KEY, JSON.stringify(safe))
      onConnected(result)
      setEditing(false)
    } catch (e) {
      setError(typeof e === 'string' ? e : e instanceof Error ? e.message : '连接失败')
    } finally {
      setLoading(false)
    }
  }

  const pickFile = async () => {
    try {
      const path = await api.pickSQLiteFile()
      if (path) update({ file: path })
    } catch {
      /* 用户取消选择时忽略 */
    }
  }

  if (info && !editing) {
    const sqliteOnly = info.driver === 'sqlite'
    return (
      <div className="conn-card connected">
        <div className="conn-status">
          <span className="dot dot-ok" />
          <span className="conn-endpoint" title={info.endpoint}>
            {info.endpoint}
          </span>
        </div>
        <div className="conn-meta">
          <span>{info.driver.toUpperCase()}</span>
          <span className="sep">·</span>
          <span>v{info.version || '?'}</span>
        </div>

        <div className="conn-ns">
          <span className="conn-ns-label">{nsLabel}</span>
          <select
            className="conn-ns-select"
            value={namespace}
            disabled={sqliteOnly || switching || options.length === 0}
            title={
              sqliteOnly
                ? 'SQLite 只有一个 main 库，切库请重新选择文件'
                : '切换后，SQL 里不写库名 / 模式名的表名会解析到这里'
            }
            onChange={(e) => void switchNamespace(e.target.value)}
          >
            {options.map((n) => (
              <option key={n} value={n}>
                {n}
              </option>
            ))}
          </select>
          {switching && <span className="conn-ns-busy">切换中…</span>}
        </div>
        {!sqliteOnly && (
          <p className="hint conn-ns-hint">
            {info.driver === 'mysql'
              ? '切库会重连到目标库，之后不必再写 库名.表名。'
              : 'PG 换的是 search_path，之后不必再写 模式名.表名。'}
          </p>
        )}
        {nsError && <div className="alert alert-error">{nsError}</div>}

        <div className="conn-actions">
          <span className="badge badge-ok">只读会话</span>
          <button className="btn btn-ghost btn-sm" onClick={() => setEditing(true)}>
            切换
          </button>
          <button
            className="btn btn-ghost btn-sm"
            onClick={async () => {
              await api.disconnect()
              onDisconnected()
              setEditing(true)
            }}
          >
            断开
          </button>
        </div>
      </div>
    )
  }

  return (
    <div className="conn-form">
      <div className="driver-tabs">
        {DRIVERS.map((d) => (
          <button
            key={d.id}
            className={`driver-tab ${cfg.driver === d.id ? 'active' : ''}`}
            onClick={() => switchDriver(d.id)}
          >
            {d.label}
          </button>
        ))}
      </div>

      {cfg.driver === 'sqlite' ? (
        <label className="field">
          <span>数据库文件</span>
          <div className="file-row">
            <input
              value={cfg.file}
              onChange={(e) => update({ file: e.target.value })}
              placeholder="C:\data\demo.db"
            />
            <button className="btn btn-ghost btn-sm" onClick={pickFile}>
              选择
            </button>
          </div>
        </label>
      ) : (
        <>
          <div className="field-row">
            <label className="field grow">
              <span>主机</span>
              <input value={cfg.host} onChange={(e) => update({ host: e.target.value })} />
            </label>
            <label className="field port">
              <span>端口</span>
              <input
                type="number"
                value={cfg.port}
                onChange={(e) => update({ port: Number(e.target.value) })}
              />
            </label>
          </div>
          <label className="field">
            <span>数据库</span>
            <input
              value={cfg.database}
              onChange={(e) => update({ database: e.target.value })}
              placeholder={cfg.driver === 'mysql' ? '例如 demo' : '例如 postgres'}
            />
          </label>
          <div className="field-row">
            <label className="field grow">
              <span>用户名</span>
              <input value={cfg.user} onChange={(e) => update({ user: e.target.value })} />
            </label>
            <label className="field grow">
              <span>密码</span>
              <input
                type="password"
                value={cfg.password}
                onChange={(e) => update({ password: e.target.value })}
                placeholder="不保存到本地"
              />
            </label>
          </div>
        </>
      )}

      {error && <div className="alert alert-error">{error}</div>}

      <button className="btn btn-primary full" onClick={submit} disabled={loading}>
        {loading ? '连接中…' : '建立只读连接'}
      </button>
      <p className="hint">
        连接后会话被强制设为只读，任何写操作都会被数据库拒绝。
      </p>
    </div>
  )
}