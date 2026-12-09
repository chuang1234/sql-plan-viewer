import type {
  ConnConfig,
  ConnInfo,
  ExplainResponse,
  GuardReport,
  Schema,
  Table,
  TableDetail,
} from './types'

type Bridge = Record<string, (...args: unknown[]) => Promise<unknown>>

function app(): Bridge {
  const w = window as unknown as { go?: { main?: { App?: Bridge } } }
  const bridge = w.go?.main?.App
  if (!bridge) {
    // 抛错误会让调用方的同步路径中断，统一改成 rejected promise
    return null as unknown as Bridge
  }
  return bridge
}

function call<T>(method: string, ...args: unknown[]): Promise<T> {
  const bridge = app()
  if (!bridge || typeof bridge[method] !== 'function') {
    return Promise.reject(new Error('Wails 运行时未就绪，请通过桌面程序启动'))
  }
  return bridge[method](...args) as Promise<T>
}

export const api = {
  connect: (cfg: ConnConfig) => call<ConnInfo>('Connect', cfg),
  useDatabase: (name: string) => call<ConnInfo>('UseDatabase', name),
  disconnect: () => call<void>('Disconnect'),
  status: () => call<ConnInfo | null>('Status'),
  schemas: () => call<Schema[]>('Schemas'),
  tables: (schema: string) => call<Table[]>('Tables', schema),
  tableDetail: (schema: string, table: string) => call<TableDetail>('TableDetail', schema, table),
  checkSQL: (sql: string) => call<GuardReport>('CheckSQL', sql),
  copyText: (text: string) => call<void>('CopyText', text),
  explain: (sql: string, analyze: boolean) => call<ExplainResponse>('Explain', sql, analyze),
  pickSQLiteFile: () => call<string>('PickSQLiteFile'),
}

export function formatBytes(n: number): string {
  if (!n || n <= 0) return '-'
  const units = ['B', 'KB', 'MB', 'GB', 'TB']
  let v = n
  let i = 0
  while (v >= 1024 && i < units.length - 1) {
    v /= 1024
    i++
  }
  return `${v.toFixed(v >= 100 || i === 0 ? 0 : 1)} ${units[i]}`
}

export function formatCount(n: number): string {
  if (!n || n <= 0) return '-'
  if (n >= 1_000_000) return `${(n / 1_000_000).toFixed(1)}M`
  if (n >= 10_000) return `${(n / 1000).toFixed(1)}K`
  return String(n)
}