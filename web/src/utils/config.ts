import type { SiteConfig, SitesApiResponse } from '@/types'

import { fetchJsonWithTimeout } from './http'

export interface SiteUrlConfig {
  readonly details: (id: string) => string | undefined
  readonly download: (id: string) => string | undefined
}

const ALLOWED_PROTOCOLS = new Set(['http:', 'https:'])
const TRAILING_SLASHES = /\/+$/
const LEADING_SLASHES = /^\/+/
const SPECIAL_BASE_URLS = new Map<string, string>([
  ['m-team', 'kp.m-team.cc'],
])

let siteUrlConfigMap = new Map<string, SiteUrlConfig>()
let pendingLoad: Promise<void> | null = null

function sanitizeHttpUrl(rawUrl: string): string | undefined {
  try {
    const parsed = new URL(rawUrl)
    if (!ALLOWED_PROTOCOLS.has(parsed.protocol)) {
      return undefined
    }
    return parsed.href
  }
  catch {
    return undefined
  }
}

function normalizeBaseUrl(site: SiteConfig): string | undefined {
  const rawBaseUrl = (SPECIAL_BASE_URLS.get(site.site) ?? site.base_url).trim().replace(TRAILING_SLASHES, '')
  if (!rawBaseUrl) {
    return undefined
  }
  const protocol = site.is_https >= 1 ? 'https' : 'http'
  const candidate = `${protocol}://${rawBaseUrl}`
  try {
    const parsed = new URL(candidate)
    if (!ALLOWED_PROTOCOLS.has(parsed.protocol) || parsed.username || parsed.password) {
      return undefined
    }
    const pathname = parsed.pathname.replace(TRAILING_SLASHES, '')
    return `${parsed.origin}${pathname}`
  }
  catch {
    return undefined
  }
}

function buildUrlBuilder(origin: string, pathTemplate: string): (id: string) => string | undefined {
  const normalizedTemplate = pathTemplate.trim().replace(LEADING_SLASHES, '')
  if (!normalizedTemplate) {
    return () => undefined
  }
  const baseUrl = `${origin}/${normalizedTemplate}`
  return (id: string) => {
    const encodedId = encodeURIComponent(id.trim())
    if (!encodedId) {
      return undefined
    }
    return sanitizeHttpUrl(baseUrl.replace('{}', encodedId))
  }
}

function isValidSiteConfig(value: unknown): value is SiteConfig {
  if (!value || typeof value !== 'object') {
    return false
  }
  const candidate = value as Partial<SiteConfig>
  return (
    typeof candidate.site === 'string'
    && candidate.site.length > 0
    && typeof candidate.base_url === 'string'
    && typeof candidate.details_page === 'string'
    && typeof candidate.download_page === 'string'
  )
}

function buildSiteConfigMap(sites: unknown[]): Map<string, SiteUrlConfig> {
  const nextMap = new Map<string, SiteUrlConfig>()

  for (const rawSite of sites) {
    if (!isValidSiteConfig(rawSite)) {
      continue
    }
    const origin = normalizeBaseUrl(rawSite)
    if (!origin) {
      continue
    }

    const details = buildUrlBuilder(origin, rawSite.details_page)
    const downloadTemplate = rawSite.download_page.includes('download.php')
      ? rawSite.download_page.replace('&passkey={passkey}', '').replace('&downhash={downHash}', '')
      : ''
    const download = downloadTemplate
      ? buildUrlBuilder(origin, downloadTemplate)
      : () => undefined

    nextMap.set(rawSite.site, { details, download })
  }

  return nextMap
}

export function getSiteUrlConfig(siteName: string): SiteUrlConfig | undefined {
  return siteUrlConfigMap.get(siteName)
}

export function loadSitesConfig(signal?: AbortSignal): Promise<void> {
  if (pendingLoad) {
    return pendingLoad
  }

  pendingLoad = (async () => {
    try {
      const json = await fetchJsonWithTimeout<SitesApiResponse>('/sites.json', { signal })
      const sites = json?.data?.sites
      if (!Array.isArray(sites)) {
        throw new TypeError('站点配置响应格式无效')
      }
      siteUrlConfigMap = buildSiteConfigMap(sites)
    }
    finally {
      pendingLoad = null
    }
  })()

  return pendingLoad
}
