import { useEffect, useState } from 'react'
import { createPortal } from 'react-dom'
import type { AdviceItem, AdviceLevel, AdviceReport } from '../types'

const LEVEL_TEXT: Record<AdviceLevel, string> = {
  block: '必须改',
  warn: '建议改',
  tip: '读图提示',
  ok: '健康',
}

async function copyText(text: string): Promise<boolean> {
  try {
    await navigator.clipboard.writeText(text)
    return true
  } catch {
    // WebView 里 clipboard API 偶尔不可用，退回老办法
    const ta = document.createElement('textarea')
    ta.value = text
    ta.style.position = 'fixed'
    ta.style.opacity = '0'
    document.body.appendChild(ta)
    ta.select()
    let ok = false
    try {
      ok = document.execCommand('copy')
    } catch {
      ok = false
    }
    document.body.removeChild(ta)
    return ok
  }
}

function CopyButton({ text, label = '复制' }: { text: string; label?: string }) {
  const [copied, setCopied] = useState(false)
  return (
    <button
      className="advice-copy"
      onClick={async () => {
        if (await copyText(text)) {
          setCopied(true)
          setTimeout(() => setCopied(false), 1400)
        }
      }}
    >
      {copied ? '已复制' : label}
    </button>
  )
}

function CodeBlock({ code }: { code: string }) {
  return (
    <div className="advice-code">
      <CopyButton text={code} />
      <pre>{code}</pre>
    </div>
  )
}

function Item({ item, onLocate }: { item: AdviceItem; onLocate: (id: string) => void }) {
  return (
    <article className={`advice-item level-${item.level}`}>
      <div className="advice-item-head">
        <span className={`advice-tag ${item.level}`}>{LEVEL_TEXT[item.level] || item.level}</span>
        <h3 className="advice-title">{item.title}</h3>
        {item.nodeId && (
          <button className="advice-locate" onClick={() => onLocate(item.nodeId)} title="在计划树中选中该节点">
            定位节点
          </button>
        )}
      </div>

      {item.why && <p className="advice-why">{item.why}</p>}

      {(item.evidence || []).length > 0 && (
        <ul className="advice-evidence">
          {(item.evidence || []).map((e, i) => (
            <li key={i}>{e}</li>
          ))}
        </ul>
      )}

      {item.fix && (
        <div className="advice-fix">
          <span className="advice-fix-label">怎么改</span>
          <p>{item.fix}</p>
        </div>
      )}

      {item.sql && <CodeBlock code={item.sql} />}
    </article>
  )
}

// 弹窗：左边原 SQL，右边诊断，方便左右对着看
function AdviceModal({
  advice,
  sql,
  onClose,
  onLocate,
}: {
  advice: AdviceReport
  sql: string
  onClose: () => void
  onLocate: (id: string) => void
}) {
  useEffect(() => {
    const onKey = (e: KeyboardEvent) => {
      if (e.key === 'Escape') onClose()
    }
    window.addEventListener('keydown', onKey)
    return () => window.removeEventListener('keydown', onKey)
  }, [onClose])

  const items = advice.items || []

  return createPortal(
    <div className="modal-mask" onMouseDown={onClose}>
      <div className="modal" onMouseDown={(e) => e.stopPropagation()}>
        <header className="modal-head">
          <span className={`advice-dot ${advice.level}`} />
          <span className="modal-title">诊断详情</span>
          <span className="modal-verdict">{advice.verdict}</span>
          <div className="spacer" />
          <span className="modal-hint">Esc 关闭</span>
          <button className="modal-close" onClick={onClose} title="关闭">
            ✕
          </button>
        </header>

        <div className="modal-body">
          <section className="modal-col">
            <div className="col-head">
              <span>SQL</span>
              <div className="spacer" />
              <CopyButton text={sql} label="复制 SQL" />
            </div>
            <div className="modal-sql">
              <pre>{sql.trim()}</pre>
            </div>
          </section>

          <section className="modal-col">
            <div className="col-head">
              <span>诊断结果</span>
              <div className="spacer" />
              <span className="col-meta">{items.length} 条</span>
            </div>
            <div className="modal-advice">
              {items.length === 0 && (
                <div className="advice-ok">
                  <span className="advice-ok-mark">✓</span>
                  <div>
                    <div className="advice-ok-title">没有发现需要改的地方</div>
                    <div className="advice-ok-desc">
                      扫描方式、连接方式、排序和估算偏差都在合理范围内。打开「实测行数」后再跑一次，能拿到真实执行数据。
                    </div>
                  </div>
                </div>
              )}
              {items.map((it, i) => (
                <Item key={`${it.id}-${i}`} item={it} onLocate={onLocate} />
              ))}
            </div>
          </section>
        </div>
      </div>
    </div>,
    document.body,
  )
}

export default function AdvicePanel({
  advice,
  sql,
  onLocate,
}: {
  advice: AdviceReport
  sql: string
  onLocate: (id: string) => void
}) {
  const [open, setOpen] = useState(true)
  const [modal, setModal] = useState(false)
  const [showTips, setShowTips] = useState(false)

  const items = advice.items || []
  const blocks = items.filter((i) => i.level === 'block')
  const warns = items.filter((i) => i.level === 'warn')
  const tips = items.filter((i) => i.level === 'tip')

  // 在弹窗里点「定位节点」时顺手把弹窗关掉，否则还是被遮着
  const locateFromModal = (id: string) => {
    setModal(false)
    onLocate(id)
  }

  return (
    <>
      <section className={`advice-card level-${advice.level}`}>
        <header className="advice-head" onClick={() => setOpen((v) => !v)}>
          <span className={`advice-dot ${advice.level}`} />
          <span className="advice-label">诊断</span>
          <span className="advice-verdict">{advice.verdict}</span>
          <div className="spacer" />
          {blocks.length > 0 && <span className="advice-count block">{blocks.length} 个必改</span>}
          {warns.length > 0 && <span className="advice-count warn">{warns.length} 个建议</span>}
          {tips.length > 0 && <span className="advice-count tip">{tips.length} 条提示</span>}
          <button
            className="advice-expand"
            title="在大窗口里左右对照查看"
            onClick={(e) => {
              e.stopPropagation()
              setModal(true)
            }}
          >
            ⤢ 弹窗查看
          </button>
          <span className="advice-toggle">{open ? '收起' : '展开'}</span>
        </header>

        {open && (
          <div className="advice-body">
            {items.length === 0 && (
              <div className="advice-ok">
                <span className="advice-ok-mark">✓</span>
                <div>
                  <div className="advice-ok-title">没有发现需要改的地方</div>
                  <div className="advice-ok-desc">
                    扫描方式、连接方式、排序和估算偏差都在合理范围内。想看得更细，可以打开「实测行数」，用真实执行数据再分析一次。
                  </div>
                </div>
              </div>
            )}

            {[...blocks, ...warns].map((it, i) => (
              <Item key={`${it.id}-${i}`} item={it} onLocate={onLocate} />
            ))}

            {tips.length > 0 && (
              <div className="advice-tips">
                <button className="advice-tips-toggle" onClick={() => setShowTips((v) => !v)}>
                  {showTips ? '▾' : '▸'} {tips.length} 条读图提示（不影响性能结论）
                </button>
                {showTips && tips.map((it, i) => <Item key={`tip-${it.id}-${i}`} item={it} onLocate={onLocate} />)}
              </div>
            )}
          </div>
        )}
      </section>

      {modal && (
        <AdviceModal advice={advice} sql={sql} onClose={() => setModal(false)} onLocate={locateFromModal} />
      )}
    </>
  )
}
