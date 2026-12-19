const DEFAULT_TIMEOUT_MS = 15_000
const RETRY_DELAY_MS = 300
const RETRYABLE_STATUS = new Set([429, 503, 504])

export class HttpError extends Error {
  readonly status: number

  constructor(status: number, statusText: string) {
    super(`HTTP ${status}${statusText ? `: ${statusText}` : ''}`)
    this.name = 'HttpError'
    this.status = status
  }
}

export interface FetchJsonOptions {
  timeoutMs?: number
  retries?: number
  signal?: AbortSignal
}

function isAbortError(error: unknown): boolean {
  return error instanceof DOMException && error.name === 'AbortError'
}

function isRetryableError(error: unknown): boolean {
  if (isAbortError(error)) {
    return false
  }
  if (error instanceof HttpError) {
    return RETRYABLE_STATUS.has(error.status)
  }
  return error instanceof TypeError
}

function delay(ms: number, signal?: AbortSignal): Promise<void> {
  return new Promise((resolve, reject) => {
    if (signal?.aborted) {
      reject(signal.reason ?? new DOMException('Aborted', 'AbortError'))
      return
    }
    let timer = 0
    const onAbort = (): void => {
      window.clearTimeout(timer)
      reject(signal?.reason ?? new DOMException('Aborted', 'AbortError'))
    }
    timer = window.setTimeout(() => {
      signal?.removeEventListener('abort', onAbort)
      resolve()
    }, ms)
    signal?.addEventListener('abort', onAbort, { once: true })
  })
}

async function fetchJsonOnce<T>(url: string, timeoutMs: number, externalSignal?: AbortSignal): Promise<T> {
  const controller = new AbortController()
  let timedOut = false

  const onExternalAbort = (): void => {
    controller.abort(externalSignal?.reason)
  }

  if (externalSignal?.aborted) {
    throw externalSignal.reason ?? new DOMException('Aborted', 'AbortError')
  }
  externalSignal?.addEventListener('abort', onExternalAbort, { once: true })

  const timer = window.setTimeout(() => {
    timedOut = true
    controller.abort(new DOMException(`请求超时（${timeoutMs}ms）`, 'TimeoutError'))
  }, timeoutMs)

  try {
    const response = await fetch(url, {
      signal: controller.signal,
      headers: { Accept: 'application/json' },
    })

    if (!response.ok) {
      throw new HttpError(response.status, response.statusText)
    }

    return (await response.json()) as T
  }
  catch (error) {
    if (timedOut) {
      throw new Error(`请求超时（${timeoutMs}ms）`, { cause: error })
    }
    throw error
  }
  finally {
    window.clearTimeout(timer)
    externalSignal?.removeEventListener('abort', onExternalAbort)
  }
}

export async function fetchJsonWithTimeout<T>(url: string, options: FetchJsonOptions = {}): Promise<T> {
  const { timeoutMs = DEFAULT_TIMEOUT_MS, retries = 1, signal } = options

  for (let attempt = 0; attempt <= retries; attempt++) {
    try {
      return await fetchJsonOnce<T>(url, timeoutMs, signal)
    }
    catch (error) {
      if (attempt >= retries || !isRetryableError(error)) {
        throw error
      }
      await delay(RETRY_DELAY_MS * (attempt + 1), signal)
    }
  }

  throw new Error('请求失败')
}
