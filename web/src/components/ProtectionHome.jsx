import { Clock } from 'lucide-react'

function formatUptime(seconds) {
  const s = Math.max(0, Math.floor(seconds || 0))
  const h = Math.floor(s / 3600)
  const m = Math.floor((s % 3600) / 60)
  const rem = s % 60
  return `${h}h ${String(m).padStart(2, '0')}m ${String(rem).padStart(2, '0')}s`
}

export function ProtectionHome({
  isConnected,
  hasAndroidBridge,
  uptimeSeconds,
  stats,
  logs,
  loaded,
  onToggleVpn,
  onSelectDomain,
  onOpenLogs,
}) {
  const recentLogs = (logs || []).slice(0, 10)
  const blockRateText = loaded ? `${(stats.block_rate ?? 0).toFixed(1)}%` : '—'

  return (
    <section className="home-grid" aria-label="VPN protection overview">
      <div className="home-rail">
        <div className="shield-card">
          <div className="shield-card__top">
            <div>
              <h1 className="view-title" style={{ marginBottom: 'var(--space-2xs)' }}>
                {isConnected ? 'DNS shield active' : 'DNS shield paused'}
              </h1>
              <p className="panel-sub">
                {hasAndroidBridge
                  ? 'IPv4 and IPv6 DNS traffic routes through the on-device filter.'
                  : 'Local console mirror; tunnel controls run inside the Android app.'}
              </p>
            </div>
            <div className="reading" aria-label="Blocked query percentage">
              {blockRateText}
              <span className="reading__label">Filtered share</span>
            </div>
          </div>

          <button
            type="button"
            className={`btn shield-btn ${isConnected ? 'shield-btn--active' : 'btn--primary'}`}
            onClick={onToggleVpn}
          >
            {isConnected ? 'Pause DNS shield' : 'Enable DNS shield'}
          </button>

          {isConnected && (
            <div className="uptime-readout">
              <Clock size={14} aria-hidden="true" />
              <span>Session {formatUptime(uptimeSeconds)}</span>
            </div>
          )}
        </div>

        <div className="oled-panel oled-panel--flush">
          <div className="panel-head">
            <h2 className="panel-title">Last 24 hours</h2>
            <span className="panel-sub">
              {stats.avg_latency_ms != null ? `Avg ${Number(stats.avg_latency_ms).toFixed(1)} ms` : 'On-device SQLite'}
            </span>
          </div>
          <div className="stats-spine">
            <div className="stat-cell">
              <span className="stat-cell__label">Queries</span>
              <span className="stat-cell__value stat-cell__value--cool">
                {loaded ? (stats.total_queries ?? 0).toLocaleString() : '—'}
              </span>
            </div>
            <div className="stat-cell">
              <span className="stat-cell__label">Blocked</span>
              <span className="stat-cell__value stat-cell__value--bad">
                {loaded ? (stats.blocked ?? 0).toLocaleString() : '—'}
              </span>
            </div>
            <div className="stat-cell">
              <span className="stat-cell__label">Block rate</span>
              <span className="stat-cell__value stat-cell__value--cool">
                {blockRateText}
              </span>
            </div>
          </div>
        </div>
      </div>

      <div className="oled-panel oled-panel--flush">
        <div className="panel-head">
          <div>
            <h2 className="panel-title">Live telemetry ledger</h2>
            <p className="panel-sub">Recent DNS resolutions filtered on device</p>
          </div>
          <button type="button" className="btn" onClick={onOpenLogs}>
            Full stream
          </button>
        </div>

        {!loaded ? (
          <div className="skeleton-stack" aria-busy="true" aria-label="Loading query ledger">
            <div className="skeleton-line" style={{ width: '84%' }} />
            <div className="skeleton-line" style={{ width: '72%' }} />
            <div className="skeleton-line" style={{ width: '90%' }} />
            <div className="skeleton-line" style={{ width: '68%' }} />
          </div>
        ) : recentLogs.length === 0 ? (
          <div style={{ padding: 'var(--space-xl) var(--space-md)', textAlign: 'center', color: 'var(--color-muted)' }}>
            <p style={{ color: 'var(--color-ink)', fontWeight: 500, marginBottom: 'var(--space-2xs)' }}>
              No DNS queries captured yet
            </p>
            <p>Enable the DNS shield or browse an app to populate the on-device resolver stream.</p>
          </div>
        ) : (
          <div>
            {recentLogs.map((log, idx) => {
              const isBlocked = log.action === 'BLOCKED'
              const isError = log.action === 'ERROR' || log.rcode === 'SERVFAIL'
              const badgeCls = isBlocked
                ? 'action-chip--blocked'
                : isError
                  ? 'action-chip--warn'
                  : 'action-chip--allowed'
              const clean = (log.domain || '').replace(/\.$/, '')
              const ch = (clean.charAt(0) || '?').toUpperCase()
              return (
                <button
                  key={log.id || `${clean}-${log.seen}-${idx}`}
                  type="button"
                  className="query-row"
                  onClick={() => onSelectDomain(clean)}
                >
                  <span className={`domain-monogram ${isBlocked ? 'domain-monogram--blocked' : ''}`} aria-hidden="true">
                    {ch}
                  </span>
                  <span className="query-row__body">
                    <span className="query-row__domain">{clean}</span>
                    <span className="query-row__meta">
                      <span>{log.type}</span>
                      <span>{log.rcode || 'NOERROR'}</span>
                      <span>{log.speed}</span>
                    </span>
                  </span>
                  <span className={`action-chip ${badgeCls}`}>{log.action}</span>
                </button>
              )
            })}
          </div>
        )}
      </div>
    </section>
  )
}
