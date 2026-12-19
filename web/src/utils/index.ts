import type { ResDataType } from '@/types'

import { fetchJsonWithTimeout } from './http'

const SIZE_UNITS = {
  KB: 1,
  MB: 1024,
  GB: 1024 * 1024,
  TB: 1024 * 1024 * 1024,
} as const

const SIZE_PATTERN = /([\d.]+)\s*(KB|MB|GB|TB)/i

export function convertSizeToKb(sizeStr: string): number {
  if (!sizeStr) {
    return 0
  }
  const match = SIZE_PATTERN.exec(sizeStr)
  if (!match?.[1] || !match[2]) {
    return 0
  }
  const value = Number.parseFloat(match[1])
  if (!Number.isFinite(value)) {
    return 0
  }
  const unit = match[2].toUpperCase() as keyof typeof SIZE_UNITS
  return value * SIZE_UNITS[unit]
}

export function parseDuplication(value: string): number {
  if (!value) {
    return 0
  }
  const num = Number.parseFloat(value)
  return Number.isFinite(num) ? num : 0
}

export async function fetchTop1000Data(signal?: AbortSignal): Promise<ResDataType> {
  const json = await fetchJsonWithTimeout<ResDataType>('/top1000.json', { signal })
  if (!json || !Array.isArray(json.items)) {
    throw new TypeError('Top1000 数据响应格式无效')
  }
  return {
    items: json.items,
    time: typeof json.time === 'string' ? json.time : '',
  }
}
