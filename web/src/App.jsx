import { useState, useEffect, useCallback } from 'react'
import { Shield, Activity, PieChart, SlidersHorizontal, RefreshCw, ShieldAlert } from 'lucide-react'
import './index.css'
import { apiRequest, cleanDomainInput } from './components/ApiClient.js'
import { ProtectionHome } from './components/ProtectionHome.jsx'
import { ActivityFeed } from './components/ActivityFeed.jsx'
import { AnalyticsDashboard } from './components/AnalyticsDashboard.jsx'
import { RulesProtection } from './components/RulesProtection.jsx'
import { DomainSheet } from './components/DomainSheet.jsx'

const VALID_TABS = new Set(['home', 'logs', 'analytics', 'protection'])
const VALID_FILTERS = new Set(['all', 'allowed', 'blocked', 'nxdomain'])

function readInitialQuery() {
  try {
    const params = new URLSearchParams(window.location.search)
    const tab = params.get('tab')
    const filter = params.get('filter')
    return {
      tab: VALID_TABS.has(tab) ? tab : 'home',
      filter: VALID_FILTERS.has(filter) ? filter : 'all',
    }
  } catch {
    return { tab: 'home', filter: 'all' }
  }
}

export default function App() {
  const initial = readInitialQuery()
  const [activeTab, setActiveTab] = useState(initial.tab)
  const [isConnected, setIsConnected] = useState(false)
  const [uptimeSeconds, setUptimeSeconds] = useState(0)
  const [hasAndroidBridge, setHasAndroidBridge] = useState(false)

  const [stats, setStats] = useState({
    total_queries: 0,
    blocked: 0,
    block_rate: 0,
    top_queried: [],
    top_blocked: [],
    history: [],
    query_type_stats: [],
    rcode_stats: [],
  })
  const [analyticsSummary, setAnalyticsSummary] = useState(null)
  const [loaded, setLoaded] = useState(false)
  const [fetchError, setFetchError] = useState('')
  const [logs, setLogs] = useState([])
  const [logFilter, setLogFilter] = useState(initial.filter)
  const [logSearch, setLogSearch] = useState('')
  const [logLimit, setLogLimit] = useState(50)
  const [analyticsTimeframe, setAnalyticsTimeframe] = useState(24)

  const [config, setConfig] = useState(null)
  const [knownLists, setKnownLists] = useState([])
  const [selectedDomain, setSelectedDomain] = useState(null)
  const [domainStats, setDomainStats] = useState(null)
  const [domainError, setDomainError] = useState('')
  const [updateInfo, setUpdateInfo] = useState(null)
  const [notice, setNotice] = useState(null)

  const [authLocked, setAuthLocked] = useState(false)
  const [passcodeInput, setPasscodeInput] = useState('')
  const [authError, setAuthError] = useState('')

  useEffect(() => {
    try {
      const params = new URLSearchParams(window.location.search)
      params.set('tab', activeTab)
      if (logFilter !== 'all') {
        params.set('filter', logFilter)
      } else {
        params.delete('filter')
      }
      const query = params.toString()
      const nextUrl = `${window.location.pathname}${query ? `?${query}` : ''}`
      window.history.replaceState(null, '', nextUrl)
    } catch {
      // history API optional in restricted webviews
    }
  }, [activeTab, logFilter])

  const showNotice = useCallback((text) => {
    setNotice(text)
  }, [])

  const hapticFeedback = () => {
    if (window.navigator && window.navigator.vibrate) {
      window.navigator.vibrate(25)
    }
  }

  const fetchData = useCallback(async () => {
    try {
      const [statsRes, logsRes, summaryRes] = await Promise.all([
        apiRequest(`/api/stats?hours=${analyticsTimeframe}`),
        apiRequest(`/api/logs?limit=${logLimit}`),
        apiRequest(`/api/analytics/summary?hours=${analyticsTimeframe}`).catch(() => null),
      ])
      if (statsRes) setStats(statsRes)
      if (logsRes) setLogs(logsRes)
      if (summaryRes) setAnalyticsSummary(summaryRes)
      setLoaded(true)
      setFetchError('')
      setAuthLocked(false)

      if (!config) {
        const cfg = await apiRequest('/api/config')
        if (cfg) {
          setConfig({
            ...cfg,
            blocklists: cfg.blocklists || [],
            custom_rules: cfg.custom_rules || [],
          })
        }
      }

      if (knownLists.length === 0) {
        const cat = await apiRequest('/api/catalog')
        if (cat) setKnownLists(cat)
      }
    } catch (err) {
      if (err.status === 401) {
        setAuthLocked(true)
      } else {
        setFetchError(err.message || 'Unable to reach local resolver API.')
      }
    }
  }, [analyticsTimeframe, logLimit, config, knownLists.length])

  const checkUpdate = useCallback(async () => {
    try {
      let currentVersion = '1.0'
      if (window.Android && typeof window.Android.getAppVersion === 'function') {
        currentVersion = window.Android.getAppVersion()
      }
      const data = await apiRequest(`/api/app/check-update?current_version=${encodeURIComponent(currentVersion)}`)
      if (data) setUpdateInfo(data)
    } catch {
      // offline or rate limited
    }
  }, [])

  useEffect(() => {
    let active = true
    const poll = async () => {
      if (!active) return
      await fetchData()
    }
    void Promise.resolve().then(poll)
    const id = setInterval(poll, 4000)
    return () => {
      active = false
      clearInterval(id)
    }
  }, [fetchData])

  useEffect(() => {
    const onUpdateError = (event) => {
      if (event?.detail) showNotice(`Update failed: ${event.detail}`)
    }
    window.addEventListener('ublockdns-update-error', onUpdateError)
    return () => window.removeEventListener('ublockdns-update-error', onUpdateError)
  }, [showNotice])

  useEffect(() => {
    let active = true
    const syncAndroidState = () => {
      if (!active) return
      const hasBridge = Boolean(window.Android && typeof window.Android.isVpnRunning === 'function')
      setHasAndroidBridge(hasBridge)
      if (hasBridge) {
        const running = Boolean(window.Android.isVpnRunning())
        setIsConnected(running)
        if (running && typeof window.Android.getVpnUptimeSeconds === 'function') {
          setUptimeSeconds(Number(window.Android.getVpnUptimeSeconds()) || 0)
        } else if (!running) {
          setUptimeSeconds(0)
        }
      }
    }
    void Promise.resolve().then(() => {
      if (!active) return
      void checkUpdate()
      syncAndroidState()
    })
    const vpnInterval = setInterval(syncAndroidState, 1000)
    return () => {
      active = false
      clearInterval(vpnInterval)
    }
  }, [checkUpdate])

  const toggleVpn = () => {
    hapticFeedback()
    if (!window.Android) {
      showNotice('VPN service controls are active inside the Android app.')
      return
    }
    if (!isConnected) {
      window.Android.startVpn()
      setIsConnected(true)
    } else {
      window.Android.stopVpn()
      setIsConnected(false)
      setUptimeSeconds(0)
    }
  }

  const saveConfig = async (nextConfig, message) => {
    const prevConfig = config
    setConfig(nextConfig)
    try {
      const saved = await apiRequest('/api/config', {
        method: 'POST',
        body: JSON.stringify(nextConfig),
      })
      if (saved) {
        setConfig({
          ...saved,
          blocklists: saved.blocklists || [],
          custom_rules: saved.custom_rules || [],
        })
      }
      if (message) showNotice(message)
      fetchData()
    } catch (err) {
      setConfig(prevConfig)
      showNotice(err.message)
    }
  }

  const toggleList = async (listUrl) => {
    hapticFeedback()
    if (!config) return
    const enabled = config.blocklists.includes(listUrl)
    const nextLists = enabled
      ? config.blocklists.filter((u) => u !== listUrl)
      : [...config.blocklists, listUrl]
    await saveConfig({ ...config, blocklists: nextLists }, 'Blocklist selection updated.')
  }

  const handleUpstreamChange = async (value) => {
    if (!config) return
    await saveConfig({ ...config, upstream_dns: value }, 'Upstream DNS updated.')
  }

  const addCustomRule = async (rawDomain, isBlock) => {
    if (!config) return
    const clean = cleanDomainInput(rawDomain)
    if (!clean) {
      showNotice('Enter a valid domain name.')
      return
    }
    const targetRule = isBlock ? `||${clean}^` : `@@||${clean}^`
    const oppositeRule = isBlock ? `@@||${clean}^` : `||${clean}^`
    const filtered = (config.custom_rules || []).filter((r) => r !== oppositeRule && r !== targetRule)
    if (domainStats && selectedDomain === clean) {
      setDomainStats((prev) => (prev ? { ...prev, is_blocked: isBlock, rule: targetRule, list_id: 9999 } : prev))
    }
    await saveConfig({ ...config, custom_rules: [...filtered, targetRule] }, `${isBlock ? 'Blocked' : 'Allowed'} ${clean}.`)
  }

  const toggleRuleState = async (ruleStr) => {
    if (!config) return
    const nextRule = ruleStr.startsWith('! ') ? ruleStr.slice(2) : `! ${ruleStr}`
    const nextRules = (config.custom_rules || []).map((r) => (r === ruleStr ? nextRule : r))
    await saveConfig({ ...config, custom_rules: nextRules }, 'Rule state updated.')
  }

  const removeRule = async (ruleStr) => {
    if (!config) return
    const nextRules = (config.custom_rules || []).filter((r) => r !== ruleStr)
    await saveConfig({ ...config, custom_rules: nextRules }, 'Custom rule deleted.')
  }

  const saveBulkRules = async (lines) => {
    if (!config) return
    await saveConfig({ ...config, custom_rules: lines }, `Saved ${lines.length} custom rules.`)
  }

  const openDomainModal = async (domain) => {
    const clean = (domain || '').replace(/\.$/, '')
    setSelectedDomain(clean)
    setDomainStats(null)
    setDomainError('')
    try {
      const ds = await apiRequest(`/api/domain/${encodeURIComponent(clean)}`)
      setDomainStats(ds)
    } catch (err) {
      setDomainError(err.message || 'Failed to load domain telemetry.')
    }
  }

  const exportData = () => {
    hapticFeedback()
    const dataStr = 'data:text/json;charset=utf-8,' + encodeURIComponent(JSON.stringify({ stats, analyticsSummary, logs }, null, 2))
    const a = document.createElement('a')
    a.setAttribute('href', dataStr)
    a.setAttribute('download', 'ublockdns_export.json')
    document.body.appendChild(a)
    a.click()
    a.remove()
    showNotice('Exported DNS stats and query logs.')
  }

  const handleDownloadUpdate = () => {
    hapticFeedback()
    if (window.Android && typeof window.Android.downloadAndInstallUpdate === 'function' && updateInfo?.download_url) {
      window.Android.downloadAndInstallUpdate(updateInfo.download_url)
      showNotice('Downloading verified APK release…')
    } else if (updateInfo?.download_url) {
      window.open(updateInfo.download_url, '_blank', 'noopener,noreferrer')
    }
  }

  const unlockConsole = async (e) => {
    e.preventDefault()
    if (!passcodeInput.trim()) {
      setAuthError('Enter your operator passcode.')
      return
    }
    setAuthError('')
    try {
      await apiRequest('/api/auth/login', {
        method: 'POST',
        body: JSON.stringify({ passcode: passcodeInput }),
      })
      setAuthLocked(false)
      setPasscodeInput('')
      fetchData()
    } catch (err) {
      setAuthError(err.message || 'Invalid passcode')
    }
  }

  const navItems = [
    { id: 'home', label: 'Shield', Icon: Shield },
    { id: 'logs', label: 'Activity', Icon: Activity },
    { id: 'analytics', label: 'Analytics', Icon: PieChart },
    { id: 'protection', label: 'Lists', Icon: SlidersHorizontal },
  ]

  if (authLocked) {
    return (
      <main className="mobile-main" style={{ justifyContent: 'center', maxWidth: '460px' }}>
        <section className="oled-panel" aria-labelledby="android-lock-heading">
          <div className="panel-head">
            <h1 id="android-lock-heading" className="view-title">Console locked</h1>
          </div>
          <form onSubmit={unlockConsole} style={{ display: 'flex', flexDirection: 'column', gap: 'var(--space-sm)' }}>
            <label htmlFor="android-passcode-input" className="panel-sub">Enter operator passcode</label>
            <input
              id="android-passcode-input"
              type="password"
              className="input mono-cell"
              value={passcodeInput}
              aria-invalid={Boolean(authError)}
              aria-describedby="android-passcode-error"
              onChange={(e) => {
                setPasscodeInput(e.target.value)
                if (authError) setAuthError('')
              }}
              autoFocus
            />
            <p id="android-passcode-error" className="field-error" role="status">
              {authError}
            </p>
            <button type="submit" className="btn btn--primary btn--full">Open console</button>
          </form>
        </section>
      </main>
    )
  }

  return (
    <>
      <header className="mobile-header">
        <div className="mobile-header__inner">
          <div className="wordmark">
            <span className="wordmark__badge" aria-hidden="true">
              <ShieldAlert size={16} aria-hidden="true" />
            </span>
            <span>uBlockDNS</span>
          </div>

          <nav className="top-rail" aria-label="Console views">
            {navItems.map(({ id, label, Icon }) => (
              <button
                key={id}
                type="button"
                className="nav-btn"
                aria-current={activeTab === id ? 'page' : undefined}
                onClick={() => {
                  hapticFeedback()
                  setActiveTab(id)
                }}
              >
                <Icon size={16} aria-hidden="true" />
                <span>{label}</span>
              </button>
            ))}
          </nav>

          <span className={`status-chip ${isConnected ? 'status-chip--ok' : 'status-chip--bad'}`}>
            {isConnected ? 'Shield active' : 'Shield off'}
          </span>
        </div>
      </header>

      {updateInfo?.available && (
        <div className="update-banner" role="region" aria-label="Application update">
          <div>
            <div style={{ fontWeight: 500, fontSize: 'var(--text-sm)', display: 'flex', alignItems: 'center', gap: 'var(--space-xs)' }}>
              <RefreshCw size={14} aria-hidden="true" />
              <span>Update v{updateInfo.latest_version} ready</span>
            </div>
            <p className="panel-sub">Security and engine updates available.</p>
          </div>
          <button type="button" className="update-banner__btn" onClick={handleDownloadUpdate}>
            Install
          </button>
        </div>
      )}

      <main className="mobile-main">
        {fetchError && (
          <div className="inline-notice inline-notice--error" role="alert">
            <span>{fetchError}</span>
            <button type="button" className="btn" onClick={fetchData}>
              Retry
            </button>
          </div>
        )}

        {notice && (
          <div className="inline-notice" role="status" aria-live="polite">
            <span>{notice}</span>
            <button type="button" className="btn" onClick={() => setNotice(null)}>
              Dismiss
            </button>
          </div>
        )}

        {activeTab === 'home' && (
          <ProtectionHome
            isConnected={isConnected}
            hasAndroidBridge={hasAndroidBridge}
            uptimeSeconds={uptimeSeconds}
            stats={stats}
            logs={logs}
            loaded={loaded}
            onToggleVpn={toggleVpn}
            onSelectDomain={openDomainModal}
            onOpenLogs={() => setActiveTab('logs')}
          />
        )}

        {activeTab === 'logs' && (
          <ActivityFeed
            logs={logs}
            loaded={loaded}
            logFilter={logFilter}
            search={logSearch}
            logLimit={logLimit}
            onFilterChange={setLogFilter}
            onSearchChange={setLogSearch}
            onResetFilters={() => {
              setLogFilter('all')
              setLogSearch('')
            }}
            onLoadMore={() => setLogLimit((l) => l + 50)}
            onSelectDomain={openDomainModal}
          />
        )}

        {activeTab === 'analytics' && (
          <AnalyticsDashboard
            stats={stats}
            analyticsSummary={analyticsSummary}
            loaded={loaded}
            timeframe={analyticsTimeframe}
            onTimeframeChange={(tf) => {
              hapticFeedback()
              setAnalyticsTimeframe(tf)
            }}
            onExport={exportData}
            onSelectDomain={openDomainModal}
          />
        )}

        {activeTab === 'protection' && (
          <RulesProtection
            config={config}
            knownLists={knownLists}
            onUpstreamChange={handleUpstreamChange}
            onToggleList={toggleList}
            onAddRule={addCustomRule}
            onToggleRule={toggleRuleState}
            onRemoveRule={removeRule}
            onSaveBulkRules={saveBulkRules}
          />
        )}
      </main>

      <nav className="bottom-nav" aria-label="Primary navigation">
        {navItems.map(({ id, label, Icon }) => (
          <button
            key={id}
            type="button"
            className="nav-btn"
            aria-current={activeTab === id ? 'page' : undefined}
            onClick={() => {
              hapticFeedback()
              setActiveTab(id)
            }}
          >
            <Icon size={20} aria-hidden="true" />
            <span>{label}</span>
          </button>
        ))}
      </nav>

      <DomainSheet
        domain={selectedDomain}
        domainStats={domainStats}
        domainError={domainError}
        knownLists={knownLists}
        onRetry={openDomainModal}
        onClose={() => setSelectedDomain(null)}
        onAddCustomRule={addCustomRule}
      />
    </>
  )
}
