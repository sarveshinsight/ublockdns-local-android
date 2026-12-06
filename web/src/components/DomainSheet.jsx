import { useEffect, useRef } from 'react'
import { X, ShieldAlert, ShieldCheck } from 'lucide-react'
import { QueryVolumeChart } from './Charts.jsx'

export function DomainSheet({ domain, domainStats, domainError, knownLists, onRetry, onClose, onAddCustomRule }) {
  const dialogRef = useRef(null)

  useEffect(() => {
    const dialog = dialogRef.current
    if (!dialog) return
    if (domain && !dialog.open) {
      dialog.showModal()
    } else if (!domain && dialog.open) {
      dialog.close()
    }
  }, [domain])

  if (!domain) return null

  const clean = domain.replace(/\.$/, '')
  const chartData = (domainStats?.history || []).map((h) => ({
    time: new Date(h.timestamp * 1000).toLocaleTimeString([], { hour: '2-digit', minute: '2-digit' }),
    queries: h.queries || 0,
    blocked: h.blocked || 0,
  }))

  const attribution = (() => {
    if (!domainStats?.is_blocked) return null
    if (domainStats.list_id === 9999) return 'Custom rule'
    if (domainStats.list_id > 0 && domainStats.list_id <= (knownLists || []).length) {
      return knownLists[domainStats.list_id - 1].name
    }
    return domainStats.rule || 'Blocklist match'
  })()

  return (
    <dialog
      ref={dialogRef}
      className="modal-dialog"
      aria-labelledby="android-domain-title"
      onCancel={(e) => {
        e.preventDefault()
        onClose()
      }}
      onClick={(e) => {
        if (e.target === dialogRef.current) onClose()
      }}
    >
      <div className="modal-dialog__body">
        <div className="panel-head" style={{ marginBottom: 0 }}>
          <h2 id="android-domain-title" className="panel-title mono-cell query-row__domain" style={{ maxWidth: '80%' }}>
            {clean}
          </h2>
          <button type="button" className="close-btn" onClick={onClose} aria-label="Close domain details">
            <X size={18} aria-hidden="true" />
          </button>
        </div>

        {domainError ? (
          <div className="inline-notice inline-notice--error" role="alert">
            <span>{domainError}</span>
            <button type="button" className="btn" onClick={() => onRetry(clean)}>Retry</button>
          </div>
        ) : !domainStats ? (
          <div className="skeleton-stack" style={{ padding: 0 }} aria-busy="true" aria-label="Loading domain telemetry">
            <div className="skeleton-line" style={{ width: '100%', height: '56px' }} />
            <div className="skeleton-line" style={{ width: '90%' }} />
          </div>
        ) : (
          <div className="stats-spine stats-spine--lined">
            <div className="stat-cell">
              <span className="stat-cell__label">Queries</span>
              <span className="stat-cell__value stat-cell__value--cool">{domainStats.queries ?? 0}</span>
            </div>
            <div className="stat-cell">
              <span className="stat-cell__label">Blocked</span>
              <span className="stat-cell__value stat-cell__value--bad">{domainStats.blocked ?? 0}</span>
            </div>
            <div className="stat-cell">
              <span className="stat-cell__label">Rate</span>
              <span className="stat-cell__value">{`${(domainStats.block_rate ?? 0).toFixed(1)}%`}</span>
            </div>
          </div>
        )}

        {domainStats?.is_blocked && (
          <div className="inline-notice inline-notice--error">
            <span>Blocked by {attribution}</span>
          </div>
        )}

        <div>
          <p className="panel-sub" style={{ marginBottom: 'var(--space-xs)' }}>Recent domain activity</p>
          <QueryVolumeChart data={chartData} />
        </div>

        <div style={{ display: 'grid', gridTemplateColumns: '1fr 1fr', gap: 'var(--space-xs)' }}>
          <button type="button" className="btn btn--danger" onClick={() => onAddCustomRule(clean, true)}>
            <ShieldAlert size={15} aria-hidden="true" />
            Block
          </button>
          <button type="button" className="btn btn--ok" onClick={() => onAddCustomRule(clean, false)}>
            <ShieldCheck size={15} aria-hidden="true" />
            Allow
          </button>
        </div>
      </div>
    </dialog>
  )
}
