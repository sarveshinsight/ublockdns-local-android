export function getAndroidBridgeToken() {
  try {
    if (window.Android && typeof window.Android.getApiToken === 'function') {
      return window.Android.getApiToken() || ''
    }
  } catch {
    return ''
  }
  return ''
}

export async function apiRequest(url, options = {}) {
  const token = getAndroidBridgeToken()
  const headers = {
    ...(options.body ? { 'Content-Type': 'application/json' } : {}),
    ...(token ? { Authorization: `Bearer ${token}` } : {}),
    ...(options.headers || {}),
  }

  const res = await fetch(url, {
    credentials: 'same-origin',
    ...options,
    headers,
  })

  if (res.status === 401) {
    const err = new Error('Authentication required')
    err.status = 401
    throw err
  }

  const text = await res.text()
  let data
  try {
    data = text ? JSON.parse(text) : null
  } catch {
    data = null
  }

  if (!res.ok) {
    const msg = (data && (data.error || data.message)) || text || `Request failed (${res.status})`
    const err = new Error(msg)
    err.status = res.status
    throw err
  }

  return data
}

export function cleanDomainInput(raw) {
  let text = (raw || '').trim()
  if (!text) return ''
  text = text.replace(/^(?:!+\s*)?(?:@@)?(?:\|\|)?(.*?)\^?$/, '$1').trim()
  if (text.startsWith('http://') || text.startsWith('https://')) {
    try {
      text = new URL(text).hostname
    } catch {
      return ''
    }
  } else if (text.includes('/')) {
    text = text.split('/')[0]
  }
  return text.replace(/\.$/, '').toLowerCase()
}

export function parseRuleForDisplay(ruleStr) {
  const isEnabled = !ruleStr.startsWith('! ')
  const text = ruleStr.replace(/^!\s*/, '')
  const isAllowed = text.startsWith('@@')
  const domain = text.replace(/^(?:@@)?\|\|(.*?)\^?$/, '$1')
  return { domain, isAllowed, isEnabled, raw: ruleStr }
}
