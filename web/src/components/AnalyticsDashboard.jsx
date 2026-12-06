import { Download } from 'lucide-react'
import {
  QueryVolumeChart,
  BlockRateLineChart,
  CumulativeLineChart,
  HorizontalBreakdown,
} from './Charts.jsx'

export function AnalyticsDashboard({
  stats,
  analyticsSummary,
  loaded,
  timeframe,
  onTimeframeChange,
  onExport,
  onSelectDomain,
}) {
  const history = stats?.history || []
  const overviewData = history.map((h) => ({
    time: new Date(h.timestamp * 1000).toLocaleTimeString([], { hour: '2-digit', minute: '2-digit' }),
    queries: h.queries || 0,
    blocked: h.blocked || 0,
  }))

  const cumulativeData = history.reduce((acc, h) => {
    const prev = acc.length > 0 ? acc[acc.length - 1].cumulative : 0
    acc.push({
      time: new Date(h.timestamp * 1000).toLocaleTimeString([], { hour: '2-digit', minute: '2-digit' }),
      cumulative: prev + (h.queries || 0),
    })
    return acc
  }, [])

  const rateData = history.map((h) => ({
    time: new Date(h.timestamp * 1000).toLocaleTimeString([], { hour: '2-digit', minute: '2-digit' }),
    rate: h.queries > 0 ? Number(((h.blocked / h.queries) * 100).toFixed(1)) : 0,
  }))

  const categories = analyticsSummary?.category_breakdown?.length
    ? analyticsSummary.category_breakdown.map((c) => ({ label: c.category, count: c.count }))
    : (() => {
        const map = { 'Ad Networks': 0, Telemetry: 0, 'Social Trackers': 0, Other: 0 }
        ;(stats?.top_blocked || []).forEach((d) => {
          const dom = (d.domain || '').toLowerCase()
          if (dom.includes('google') || dom.includes('amazon') || dom.includes('doubleclick') || dom.includes('ads')) {
            map['Ad Networks'] += d.count
          } else if (dom.includes('metric') || dom.includes('analytic') || dom.includes('telemetry') || dom.includes('log')) {
            map.Telemetry += d.count
          } else if (dom.includes('facebook') || dom.includes('meta') || dom.includes('tiktok')) {
            map['Social Trackers'] += d.count
          } else {
            map.Other += d.count
          }
        })
        return Object.entries(map).map(([name, value]) => ({ name, value })).filter((x) => x.value > 0)
      })()

  const highEntropy = analyticsSummary?.high_entropy_alerts || []
  const rcodeStats = ((stats?.rcode_stats?.length ? stats.rcode_stats : analyticsSummary?.rcode_stats) || []).map((r) => ({
    label: r.rcode,
    count: r.count,
  }))
  const queryTypes = (stats?.query_type_stats || []).map((q) => ({ label: q.type, count: q.count }))

  return (
    <section style={{ display: 'flex', flexDirection: 'column', gap: 'var(--space-md)' }} aria-label="Analytics dashboard">
      <div className="oled-panel">
        <div className="panel-head" style={{ marginBottom: 'var(--space-sm)' }}>
          <div>
            <h1 className="view-title" style={{ marginBottom: 'var(--space-2xs)' }}>Traffic analytics</h1>
            <p className="panel-sub">On-device aggregations and entropy risk scan</p>
          </div>
          <button type="button" className="btn" onClick={onExport}>
            <Download size={15} aria-hidden="true" />
            Export JSON
          </button>
        </div>

        <div className="filter-bar" role="group" aria-label="Analytics timeframe">
          {[
            { label: '1 hour', val: 1 },
            { label: '24 hours', val: 24 },
            { label: '7 days', val: 168 },
            { label: '30 days', val: 720 },
          ].map((tf) => (
            <button
              key={tf.val}
              type="button"
              className="filter-chip"
              aria-pressed={timeframe === tf.val}
              onClick={() => onTimeframeChange(tf.val)}
            >
              {tf.label}
            </button>
          ))}
        </div>
      </div>

      {!loaded ? (
        <div className="oled-panel" aria-busy="true" aria-label="Loading analytics telemetry">
          <div className="skeleton-stack" style={{ padding: 0 }}>
            <div className="skeleton-line" style={{ width: '55%' }} />
            <div className="skeleton-line" style={{ width: '90%', height: '140px' }} />
          </div>
        </div>
      ) : (
        <>
          <div className="oled-panel">
            <div className="panel-head">
              <h2 className="panel-title">Query volume</h2>
              <span className="panel-sub">Allowed vs blocked</span>
            </div>
            <QueryVolumeChart data={overviewData} />
          </div>

          <div className="analytics-grid">
            <div className="oled-panel">
              <div className="panel-head">
                <h3 className="panel-title--sub">Block rate trend</h3>
                <span className="panel-sub">Percent blocked per bucket</span>
              </div>
              <BlockRateLineChart data={rateData} />
            </div>

            <div className="oled-panel">
              <div className="panel-head">
                <h3 className="panel-title--sub">Cumulative queries</h3>
                <span className="panel-sub">Running window total</span>
              </div>
              <CumulativeLineChart data={cumulativeData} />
            </div>

            <div className="oled-panel">
              <div className="panel-head">
                <h3 className="panel-title--sub">Top requested domains</h3>
                <span className="panel-sub">Tap any domain to inspect</span>
              </div>
              <HorizontalBreakdown items={stats?.top_queried || []} tone="cool" onSelect={onSelectDomain} />
            </div>

            <div className="oled-panel">
              <div className="panel-head">
                <h3 className="panel-title--sub">Top blocked domains</h3>
                <span className="panel-sub">Sinkholed trackers</span>
              </div>
              <HorizontalBreakdown items={stats?.top_blocked || []} tone="bad" onSelect={onSelectDomain} />
            </div>

            <div className="oled-panel">
              <div className="panel-head">
                <h3 className="panel-title--sub">Record types and responses</h3>
                <span className="panel-sub">Timeframe distribution</span>
              </div>
              <HorizontalBreakdown items={queryTypes} tone="cool" />
              {rcodeStats.length > 0 && (
                <div style={{ marginTop: 'var(--space-md)', paddingTop: 'var(--space-sm)', borderTop: 'var(--rule-hair) solid var(--color-rule)', display: 'flex', flexWrap: 'wrap', gap: 'var(--space-xs)' }}>
                  {rcodeStats.map((r) => (
                    <span key={r.label} className="action-chip">
                      {r.label}{' '}
                      <span className="mono-cell" style={{ fontWeight: 500 }}>{r.count}</span>
                    </span>
                  ))}
                </div>
              )}
            </div>

            <div className="oled-panel">
              <div className="panel-head">
                <h3 className="panel-title--sub">Threat categories</h3>
                <span className="panel-sub">Blocked traffic breakdown</span>
              </div>
              <HorizontalBreakdown items={categories} tone="bad" />
            </div>
          </div>

          <div className="oled-panel">
            <div className="panel-head">
              <h2 className="panel-title">High-entropy subdomain watchlist</h2>
              <span className="panel-sub">
                {analyticsSummary?.avg_entropy != null
                  ? `Mean ${Number(analyticsSummary.avg_entropy).toFixed(2)} bits`
                  : 'On-device Shannon entropy >= 3.6 bits'}
              </span>
            </div>
            {highEntropy.length === 0 ? (
              <p className="panel-sub">No high-entropy subdomains detected on this device.</p>
            ) : (
              <div>
                {highEntropy.map((item) => (
                  <button
                    key={item.domain}
                    type="button"
                    className="query-row"
                    style={{ paddingInline: 0 }}
                    onClick={() => onSelectDomain(item.domain)}
                  >
                    <span className="query-row__body">
                      <span className="query-row__domain">{item.domain}</span>
                      <span className="query-row__meta">
                        <span>Entropy {(item.entropy ?? 0).toFixed(2)} b</span>
                        <span>Queries {item.count ?? 1}</span>
                      </span>
                    </span>
                    <span className="action-chip action-chip--warn">{item.action || 'Flagged'}</span>
                  </button>
                ))}
              </div>
            )}
          </div>
        </>
      )}
    </section>
  )
}
