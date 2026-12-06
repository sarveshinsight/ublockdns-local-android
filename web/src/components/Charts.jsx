import {
  AreaChart,
  Area,
  LineChart,
  Line,
  XAxis,
  YAxis,
  CartesianGrid,
  Tooltip,
  ResponsiveContainer,
} from 'recharts'

export function OledTooltip({ active, payload, label }) {
  if (!active || !payload || payload.length === 0) return null
  return (
    <div className="chart-tooltip">
      <div className="mono-cell" style={{ color: 'var(--color-muted)', marginBottom: 'var(--space-3xs)' }}>
        {label}
      </div>
      {payload.map((entry) => (
        <div key={entry.dataKey} className="mono-cell" style={{ display: 'flex', justifyContent: 'space-between', gap: 'var(--space-md)' }}>
          <span>{entry.name || entry.dataKey}</span>
          <span>{typeof entry.value === 'number' ? entry.value.toLocaleString() : entry.value}</span>
        </div>
      ))}
    </div>
  )
}

export function QueryVolumeChart({ data }) {
  if (!data || data.length === 0) {
    return <p className="panel-sub">No query history recorded for this window yet.</p>
  }
  return (
    <div className="chart-box" role="img" aria-label="Query volume and blocked queries over time">
      <ResponsiveContainer width="100%" height="100%">
        <AreaChart data={data} margin={{ top: 8, right: 8, left: 0, bottom: 0 }}>
          <defs>
            <linearGradient id="colorTotal" x1="0" y1="0" x2="0" y2="1">
              <stop offset="5%" stopColor="var(--color-cool)" stopOpacity={0.28} />
              <stop offset="95%" stopColor="var(--color-cool)" stopOpacity={0} />
            </linearGradient>
            <linearGradient id="colorBlocked" x1="0" y1="0" x2="0" y2="1">
              <stop offset="5%" stopColor="var(--color-bad)" stopOpacity={0.32} />
              <stop offset="95%" stopColor="var(--color-bad)" stopOpacity={0} />
            </linearGradient>
          </defs>
          <CartesianGrid stroke="var(--color-grid)" vertical={false} />
          <XAxis dataKey="time" stroke="var(--color-muted)" fontSize={11} tickLine={false} axisLine={{ stroke: 'var(--color-rule)' }} minTickGap={20} />
          <YAxis stroke="var(--color-muted)" fontSize={11} tickLine={false} axisLine={false} width={34} />
          <Tooltip content={<OledTooltip />} />
          <Area type="monotone" dataKey="queries" name="Total queries" stroke="var(--color-cool)" strokeWidth={2} fill="url(#colorTotal)" isAnimationActive={false} />
          <Area type="monotone" dataKey="blocked" name="Blocked" stroke="var(--color-bad)" strokeWidth={2} fill="url(#colorBlocked)" isAnimationActive={false} />
        </AreaChart>
      </ResponsiveContainer>
    </div>
  )
}

export function BlockRateLineChart({ data }) {
  if (!data || data.length === 0) {
    return <p className="panel-sub">No block rate points in this timeframe.</p>
  }
  return (
    <div className="chart-box" role="img" aria-label="Block rate percentage over time">
      <ResponsiveContainer width="100%" height="100%">
        <LineChart data={data} margin={{ top: 8, right: 8, left: 0, bottom: 0 }}>
          <CartesianGrid stroke="var(--color-grid)" vertical={false} />
          <XAxis dataKey="time" stroke="var(--color-muted)" fontSize={11} tickLine={false} axisLine={{ stroke: 'var(--color-rule)' }} minTickGap={20} />
          <YAxis stroke="var(--color-muted)" fontSize={11} tickLine={false} axisLine={false} width={34} domain={[0, 100]} />
          <Tooltip content={<OledTooltip />} />
          <Line type="monotone" dataKey="rate" name="Block rate %" stroke="var(--color-cool)" strokeWidth={2} dot={false} isAnimationActive={false} />
        </LineChart>
      </ResponsiveContainer>
    </div>
  )
}

export function CumulativeLineChart({ data }) {
  if (!data || data.length === 0) {
    return <p className="panel-sub">No cumulative traffic points yet.</p>
  }
  return (
    <div className="chart-box" role="img" aria-label="Cumulative DNS queries over time">
      <ResponsiveContainer width="100%" height="100%">
        <LineChart data={data} margin={{ top: 8, right: 8, left: 0, bottom: 0 }}>
          <CartesianGrid stroke="var(--color-grid)" vertical={false} />
          <XAxis dataKey="time" stroke="var(--color-muted)" fontSize={11} tickLine={false} axisLine={{ stroke: 'var(--color-rule)' }} minTickGap={20} />
          <YAxis stroke="var(--color-muted)" fontSize={11} tickLine={false} axisLine={false} width={38} />
          <Tooltip content={<OledTooltip />} />
          <Line type="monotone" dataKey="cumulative" name="Cumulative queries" stroke="var(--color-ok)" strokeWidth={2} dot={false} isAnimationActive={false} />
        </LineChart>
      </ResponsiveContainer>
    </div>
  )
}

export function HorizontalBreakdown({ items, tone = 'cool', onSelect }) {
  if (!items || items.length === 0) {
    return <p className="panel-sub">No entries recorded yet.</p>
  }
  const maxVal = Math.max(1, ...items.map((x) => x.value || x.count || 0))
  return (
    <div>
      {items.map((item) => {
        const val = item.value ?? item.count ?? 0
        const label = item.label || item.domain || item.type || item.name || ''
        const pct = Math.max(2, Math.round((val / maxVal) * 100))
        return (
          <div key={label} className="bar-row">
            {onSelect ? (
              <button
                type="button"
                className="btn"
                style={{ minHeight: '36px', padding: '0 var(--space-xs)', justifyContent: 'flex-start', border: 'none', backgroundColor: 'transparent', textAlign: 'left', overflow: 'hidden' }}
                onClick={() => onSelect(label)}
              >
                <span className="query-row__domain">{label}</span>
              </button>
            ) : (
              <span className="query-row__label">{label}</span>
            )}
            <span className="mono-cell" style={{ fontSize: 'var(--text-sm)', color: 'var(--color-ink-2)' }}>
              {val.toLocaleString()}
            </span>
            <div className="bar-track" aria-hidden="true">
              <div className={tone === 'bad' ? 'bar-fill--bad' : 'bar-fill--cool'} style={{ width: `${pct}%` }} />
            </div>
          </div>
        )
      })}
    </div>
  )
}
