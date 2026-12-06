export function ActivityFeed({
  logs,
  loaded,
  logFilter,
  search,
  logLimit,
  onFilterChange,
  onSearchChange,
  onResetFilters,
  onLoadMore,
  onSelectDomain,
}) {
  const filtered = (logs || []).filter((log) => {
    if (logFilter === 'allowed' && log.action !== 'ALLOWED') return false
    if (logFilter === 'blocked' && log.action !== 'BLOCKED') return false
    if (logFilter === 'nxdomain' && log.rcode !== 'NXDOMAIN') return false
    if (search.trim()) {
      return (log.domain || '').toLowerCase().includes(search.trim().toLowerCase())
    }
    return true
  })

  return (
    <section className="oled-panel oled-panel--flush" aria-label="Recent DNS queries">
      <div className="panel-head">
        <div>
          <h1 className="view-title" style={{ marginBottom: 'var(--space-2xs)' }}>DNS activity stream</h1>
          <p className="panel-sub">{filtered.length} entries shown</p>
        </div>
        <div className="filter-bar" role="group" aria-label="Filter queries by outcome">
          {[
            { id: 'all', label: 'All' },
            { id: 'allowed', label: 'Allowed' },
            { id: 'blocked', label: 'Blocked' },
            { id: 'nxdomain', label: 'NXDOMAIN' },
          ].map((opt) => (
            <button
              key={opt.id}
              type="button"
              className="filter-chip"
              aria-pressed={logFilter === opt.id}
              onClick={() => onFilterChange(opt.id)}
            >
              {opt.label}
            </button>
          ))}
        </div>
      </div>

      <div style={{ padding: 'var(--space-sm) var(--space-md)', borderBottom: 'var(--rule-hair) solid var(--color-rule)' }}>
        <label htmlFor="android-log-search" className="visually-hidden">Search domains</label>
        <input
          id="android-log-search"
          type="search"
          className="input"
          value={search}
          onChange={(e) => onSearchChange(e.target.value)}
          placeholder="Search queried domains…"
        />
      </div>

      {!loaded ? (
        <div className="skeleton-stack" aria-busy="true" aria-label="Loading query stream">
          <div className="skeleton-line" style={{ width: '80%' }} />
          <div className="skeleton-line" style={{ width: '65%' }} />
          <div className="skeleton-line" style={{ width: '92%' }} />
        </div>
      ) : filtered.length === 0 ? (
        <div style={{ padding: 'var(--space-xl) var(--space-md)', textAlign: 'center', color: 'var(--color-muted)', display: 'flex', flexDirection: 'column', alignItems: 'center', gap: 'var(--space-sm)' }}>
          <div>
            <p style={{ color: 'var(--color-ink)', fontWeight: 500, marginBottom: 'var(--space-2xs)' }}>
              No DNS queries match this filter
            </p>
            <p>Clear your domain search or reset outcome filters to see live device lookups.</p>
          </div>
          {(logFilter !== 'all' || search.trim() !== '') && (
            <button type="button" className="btn" onClick={onResetFilters}>
              Clear filters
            </button>
          )}
        </div>
      ) : (
        <>
          <div>
            {filtered.map((log, idx) => {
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
          {(logs || []).length >= logLimit && (
            <div style={{ padding: 'var(--space-md)' }}>
              <button type="button" className="btn btn--full" onClick={onLoadMore}>
                Load older queries
              </button>
            </div>
          )}
        </>
      )}
    </section>
  )
}
