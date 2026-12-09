export type Driver = 'mysql' | 'postgres' | 'sqlite'

export interface ConnConfig {
  driver: Driver
  host: string
  port: number
  user: string
  password: string
  database: string
  file: string
}

export interface ConnInfo {
  driver: string
  version: string
  database: string
  endpoint: string
  readOnly: boolean
  /** 不写库名时解析到哪：MySQL 的库名 / PG 的首个 search_path 模式 / SQLite 的 main */
  namespace?: string
  /** node：逐节点真实行数；total：只有整条查询的真实返回行数；none：不支持实测 */
  analyzeMode?: 'node' | 'total' | 'none'
  analyzeNote?: string
}

export interface Schema {
  name: string
  tables: number
}

export interface Table {
  schema: string
  name: string
  type: string
  rows: number
  size: number
  comment: string
}

export interface Column {
  name: string
  type: string
  nullable: boolean
  default: string
  key: string
  extra: string
  comment: string
}

export interface Index {
  name: string
  columns: string[]
  unique: boolean
  type: string
}

export interface TableDetail {
  table: Table
  columns: Column[]
  indexes: Index[]
  ddl: string
}

export interface KV {
  k: string
  v: string
}

export interface PlanNode {
  id: string
  kind: string
  title: string
  sub: string
  rows: string
  cost: number
  costShare: number
  flags: string[] | null
  details: KV[] | null
  children: PlanNode[] | null
  depth: number
  seq: number
  estRows: number
  actualRows: number
  hasActual: boolean
  actualMs: number
  loops: number
  rowRatio: number
}

export interface PlanResult {
  driver: string
  explainSql: string
  root: PlanNode | null
  raw: string
  totalCost: number
  elapsedMs: number
  notes: string[] | null
  analyzed: boolean
  execMs: number
}

export interface GuardCheck {
  label: string
  ok: boolean
  detail: string
}

export interface GuardReport {
  allowed: boolean
  statement: string
  reason: string
  checks: GuardCheck[] | null
  digest: string
}

export type AdviceLevel = 'block' | 'warn' | 'tip' | 'ok'

export interface AdviceItem {
  id: string
  level: AdviceLevel
  title: string
  why: string
  evidence: string[] | null
  fix: string
  sql: string
  nodeId: string
  table: string
}

export interface AdviceStats {
  nodes: number
  seqScans: number
  diskSorts: number
  maxDevRatio: number
  maxDevNode: string
  execMs: number
  analyzed: boolean
}

export interface AdviceReport {
  verdict: string
  level: AdviceLevel
  items: AdviceItem[] | null
  stats: AdviceStats
  ok: boolean
}

export interface ExplainResponse {
  report: GuardReport
  result: PlanResult | null
  advice: AdviceReport | null
  error: string
}