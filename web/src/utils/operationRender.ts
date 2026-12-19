import type { ICellRendererParams } from 'ag-grid-community'

import type { DataType } from '../types'

import { getSiteUrlConfig } from './config'

function createExternalLink(href: string, label: string): HTMLAnchorElement {
  const link = document.createElement('a')
  link.href = href
  link.target = '_blank'
  link.rel = 'noopener noreferrer'
  link.textContent = label
  return link
}

export function operationRender(params: ICellRendererParams<DataType>): HTMLElement | null {
  const data = params.data
  if (!data) {
    return null
  }

  const urlConfig = getSiteUrlConfig(data.siteName)
  if (!urlConfig) {
    return null
  }

  const detailsUrl = urlConfig.details(data.siteid)
  const downloadUrl = urlConfig.download(data.siteid)
  if (!detailsUrl && !downloadUrl) {
    return null
  }

  const container = document.createElement('div')
  container.className = 'op-links'

  if (detailsUrl) {
    container.appendChild(createExternalLink(detailsUrl, '查看详情'))
  }
  if (downloadUrl) {
    container.appendChild(createExternalLink(downloadUrl, '下载种子'))
  }

  return container
}
