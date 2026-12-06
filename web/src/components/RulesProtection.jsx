import { useState } from 'react'
import { X, ShieldAlert, ShieldCheck } from 'lucide-react'
import { parseRuleForDisplay, cleanDomainInput } from './ApiClient.js'

const UPSTREAM_PROFILES = [
  { name: 'Automatic (Cloudflare + Google DoT)', value: '1.1.1.1:853,8.8.8.8:853' },
  { name: 'Privacy Focus (Cloudflare + Quad9 DoT)', value: '1.1.1.1:853,9.9.9.9:853' },
  { name: 'Security Focus (Quad9 + AdGuard DoT)', value: '9.9.9.9:853,94.140.14.14:853' },
  { name: 'Filtering Focus (AdGuard + Cloudflare Family)', value: '94.140.14.14:853,1.1.1.3:853' },
  { name: 'Google Public DNS (DoT)', value: '8.8.8.8:853' },
  { name: 'Cloudflare (DoT)', value: '1.1.1.1:853' },
  { name: 'Quad9 (DoT)', value: '9.9.9.9:853' },
  { name: 'AdGuard DNS (DoT)', value: '94.140.14.14:853' },
]

export function RulesProtection({
  config,
  knownLists,
  onUpstreamChange,
  onToggleList,
  onAddRule,
  onToggleRule,
  onRemoveRule,
  onSaveBulkRules,
}) {
  const [listSearch, setListSearch] = useState('')
  const [ruleInput, setRuleInput] = useState('')
  const [ruleError, setRuleError] = useState('')
  const [showBulk, setShowBulk] = useState(false)
  const [bulkText, setBulkText] = useState('')

  const isLoading = !config

  const filteredLists = (knownLists || []).filter(
    (l) =>
      l.name.toLowerCase().includes(listSearch.trim().toLowerCase()) ||
      l.desc.toLowerCase().includes(listSearch.trim().toLowerCase()),
  )

  const openBulkEditor = () => {
    setBulkText((config?.custom_rules || []).join('\n'))
    setShowBulk((v) => !v)
  }

  const submitRule = (isBlock) => {
    const clean = cleanDomainInput(ruleInput)
    if (!clean) {
      setRuleError('Enter a valid hostname such as example.com.')
      return
    }
    setRuleError('')
    onAddRule(clean, isBlock)
    setRuleInput('')
  }

  return (
    <section style={{ display: 'flex', flexDirection: 'column', gap: 'var(--space-md)' }} aria-label="Protection settings">
      <div className="view-head">
        <div>
          <h1 className="view-title" style={{ marginBottom: 'var(--space-2xs)' }}>Resolver and filter lists</h1>
          <p className="panel-sub">Upstream DNS-over-TLS profile, blocklist feeds, and custom exceptions</p>
        </div>
      </div>

      <div className="oled-panel">
        <div className="panel-head">
          <h2 className="panel-title">Upstream DNS resolver</h2>
        </div>
        <label htmlFor="android-upstream-select" className="visually-hidden">Upstream DNS provider</label>
        <select
          id="android-upstream-select"
          className="select"
          disabled={isLoading}
          value={config?.upstream_dns || '1.1.1.1:853,8.8.8.8:853'}
          onChange={(e) => onUpstreamChange(e.target.value)}
        >
          {UPSTREAM_PROFILES.map((p) => (
            <option key={p.value} value={p.value}>{p.name}</option>
          ))}
        </select>
        <p className="panel-sub" style={{ marginTop: 'var(--space-xs)' }}>
          Allowed queries forward concurrently over DNS-over-TLS on port 853.
        </p>
      </div>

      <div className="rules-grid">
        <div className="oled-panel oled-panel--flush">
          <div className="panel-head">
            <div>
              <h2 className="panel-title">Blocklist feeds</h2>
              <p className="panel-sub">
                {isLoading ? 'Loading catalog…' : `${(config?.blocklists || []).length} of ${(knownLists || []).length} feeds active`}
              </p>
            </div>
          </div>
          <div style={{ padding: 'var(--space-sm) var(--space-md)', borderBottom: 'var(--rule-hair) solid var(--color-rule)' }}>
            <label htmlFor="android-list-search" className="visually-hidden">Filter blocklists</label>
            <input
              id="android-list-search"
              type="search"
              className="input"
              value={listSearch}
              onChange={(e) => setListSearch(e.target.value)}
              placeholder="Filter feeds…"
            />
          </div>
          {isLoading ? (
            <div className="skeleton-stack" aria-busy="true" aria-label="Loading blocklist feeds">
              <div className="skeleton-line" style={{ width: '78%' }} />
              <div className="skeleton-line" style={{ width: '90%' }} />
              <div className="skeleton-line" style={{ width: '64%' }} />
            </div>
          ) : (
            <div>
              {filteredLists.map((list) => {
                const active = (config?.blocklists || []).includes(list.url)
                return (
                  <div key={list.url} className="toggle-row">
                    <div className="toggle-info">
                      <div className="toggle-info__title">{list.name}</div>
                      <p className="toggle-info__desc">{list.desc}</p>
                    </div>
                    <label className="switch" aria-label={`Toggle ${list.name}`}>
                      <input
                        type="checkbox"
                        checked={active}
                        onChange={() => onToggleList(list.url)}
                      />
                      <span className="slider" />
                    </label>
                  </div>
                )
              })}
            </div>
          )}
        </div>

        <div className="oled-panel">
          <div className="panel-head">
            <div>
              <h2 className="panel-title">Custom rules</h2>
              <p className="panel-sub">{(config?.custom_rules || []).length} rules configured</p>
            </div>
            <button type="button" className="btn" disabled={isLoading} onClick={openBulkEditor}>
              {showBulk ? 'Rule builder' : 'Bulk edit'}
            </button>
          </div>

          {showBulk ? (
            <div style={{ display: 'flex', flexDirection: 'column', gap: 'var(--space-sm)' }}>
              <label htmlFor="android-bulk-rules" className="visually-hidden">Custom rules text</label>
              <textarea
                id="android-bulk-rules"
                className="textarea"
                value={bulkText}
                onChange={(e) => setBulkText(e.target.value)}
                placeholder={"||ads.example.com^\n@@||trusted.example.com^"}
              />
              <button
                type="button"
                className="btn btn--primary btn--full"
                onClick={() => {
                  const lines = bulkText.split(/\r?\n/).map((l) => l.trim()).filter(Boolean)
                  onSaveBulkRules(lines)
                  setShowBulk(false)
                }}
              >
                Save custom rules
              </button>
            </div>
          ) : (
            <div style={{ display: 'flex', flexDirection: 'column', gap: 'var(--space-sm)' }}>
              <div>
                <label htmlFor="android-rule-input" className="visually-hidden">Add domain rule</label>
                <input
                  id="android-rule-input"
                  type="text"
                  className="input mono-cell"
                  value={ruleInput}
                  aria-invalid={Boolean(ruleError)}
                  aria-describedby="android-rule-error"
                  onChange={(e) => {
                    setRuleInput(e.target.value)
                    if (ruleError) setRuleError('')
                  }}
                  placeholder="example.com"
                />
                <p id="android-rule-error" className="field-error" role="status">
                  {ruleError}
                </p>
              </div>
              <div style={{ display: 'grid', gridTemplateColumns: '1fr 1fr', gap: 'var(--space-xs)' }}>
                <button
                  type="button"
                  className="btn btn--danger"
                  disabled={isLoading}
                  onClick={() => submitRule(true)}
                >
                  <ShieldAlert size={15} aria-hidden="true" />
                  Block
                </button>
                <button
                  type="button"
                  className="btn btn--ok"
                  disabled={isLoading}
                  onClick={() => submitRule(false)}
                >
                  <ShieldCheck size={15} aria-hidden="true" />
                  Allow
                </button>
              </div>

              {(config?.custom_rules || []).length === 0 ? (
                <p className="panel-sub">No custom allow or block rules added yet.</p>
              ) : (
                <div>
                  {config.custom_rules.map((ruleStr) => {
                    const { domain, isAllowed, isEnabled, raw } = parseRuleForDisplay(ruleStr)
                    return (
                      <div key={raw} className="toggle-row" style={{ paddingInline: 0 }}>
                        <div className="toggle-info" style={{ display: 'flex', alignItems: 'center', gap: 'var(--space-xs)' }}>
                          <span className={`action-chip ${isAllowed ? 'action-chip--allowed' : 'action-chip--blocked'}`}>
                            {isAllowed ? 'Allow' : 'Block'}
                          </span>
                          <span
                            className="query-row__domain"
                            style={{
                              color: isEnabled ? 'var(--color-ink)' : 'var(--color-muted)',
                              textDecoration: isEnabled ? 'none' : 'line-through',
                            }}
                          >
                            {domain}
                          </span>
                        </div>
                        <div style={{ display: 'flex', alignItems: 'center', gap: 'var(--space-xs)' }}>
                          <label className="switch" aria-label={`Toggle rule ${domain}`}>
                            <input
                              type="checkbox"
                              checked={isEnabled}
                              onChange={() => onToggleRule(raw)}
                            />
                            <span className="slider" />
                          </label>
                          <button
                            type="button"
                            className="close-btn"
                            onClick={() => onRemoveRule(raw)}
                            aria-label={`Delete rule ${domain}`}
                          >
                            <X size={16} aria-hidden="true" />
                          </button>
                        </div>
                      </div>
                    )
                  })}
                </div>
              )}
            </div>
          )}
        </div>
      </div>
    </section>
  )
}
