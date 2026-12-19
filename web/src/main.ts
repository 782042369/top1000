import type { GridApi, GridOptions } from 'ag-grid-community'

import { AG_GRID_LOCALE_CN } from '@ag-grid-community/locale'
import {
  ClientSideRowModelApiModule,
  ClientSideRowModelModule,
  ColumnApiModule,
  createGrid,
  CsvExportModule,
  LocaleModule,
  ModuleRegistry,
  RenderApiModule,
  TextFilterModule,
  themeAlpine,
} from 'ag-grid-community'

import './index.css'
import type { DataType } from './types'

import {
  ACTIONS_COL_ID,
  buildExportColumnDefs,
  columnDefs,
  DEFAULT_EXPORT_COLUMN_KEYS,
  defaultColDef,
  interactionConfig,
  performanceConfig,
} from './gridConfig'
import { fetchTop1000Data } from './utils'
import { loadSitesConfig } from './utils/config'

const ROOT_SELECTOR = '#root'
const STATUS_BAR_SELECTOR = '#statusBar'
const EXPORT_CSV_SELECTOR = '#exportCsv'
const EXPORT_EXCEL_SELECTOR = '#exportExcel'

ModuleRegistry.registerModules([
  ClientSideRowModelModule,
  ClientSideRowModelApiModule,
  ColumnApiModule,
  RenderApiModule,
  TextFilterModule,
  LocaleModule,
  CsvExportModule,
])

interface AppState {
  dataTime: string
  rowCount: number
  sitesError: boolean
  top1000Ready: boolean
  exportError: string | null
  exportingExcel: boolean
}

const state: AppState = {
  dataTime: '',
  rowCount: 0,
  sitesError: false,
  top1000Ready: false,
  exportError: null,
  exportingExcel: false,
}

let gridApi: GridApi<DataType> | null = null
let requestController: AbortController | null = null
let statusRetryController: AbortController | null = null
let fatalRetryController: AbortController | null = null
const listenerController = new AbortController()

function getExportFileName(extension: 'csv' | 'xlsx'): string {
  const now = new Date()
  const year = now.getFullYear()
  const month = String(now.getMonth() + 1).padStart(2, '0')
  const day = String(now.getDate()).padStart(2, '0')
  return `top1000-${year}-${month}-${day}.${extension}`
}

function getExportColumnIds(api: GridApi<DataType>): string[] {
  const displayedColumns = api.getAllDisplayedColumns()
  if (displayedColumns.length === 0) {
    return DEFAULT_EXPORT_COLUMN_KEYS
  }
  const ids: string[] = []
  for (const column of displayedColumns) {
    const colId = column.getColId()
    if (colId !== ACTIONS_COL_ID) {
      ids.push(colId)
    }
  }
  return ids.length > 0 ? ids : DEFAULT_EXPORT_COLUMN_KEYS
}

function renderStatusBar(): void {
  const statusBar = document.querySelector<HTMLElement>(STATUS_BAR_SELECTOR)
  if (!statusBar) {
    return
  }
  statusRetryController?.abort()
  statusRetryController = null
  statusBar.replaceChildren()
  statusBar.classList.remove('toolbar-status--error')

  if (state.exportError) {
    statusBar.classList.add('toolbar-status--error')
    const msg = document.createElement('span')
    msg.textContent = state.exportError
    statusBar.appendChild(msg)
    return
  }

  if (state.sitesError) {
    statusBar.classList.add('toolbar-status--error')
    const msg = document.createElement('span')
    msg.textContent = '站点配置加载失败，操作链接暂不可用'
    const retryBtn = document.createElement('button')
    retryBtn.type = 'button'
    retryBtn.className = 'toolbar-retry-btn'
    retryBtn.textContent = '重试配置'
    statusRetryController = new AbortController()
    retryBtn.addEventListener('click', () => {
      void retrySitesConfig()
    }, { once: true, signal: statusRetryController.signal })
    statusBar.append(msg, retryBtn)
    return
  }

  if (!state.top1000Ready) {
    return
  }

  const parts: string[] = []
  if (state.dataTime) {
    parts.push(`更新于 ${state.dataTime}`)
  }
  parts.push(`共 ${state.rowCount} 条`)
  const text = document.createElement('span')
  text.textContent = parts.join(' · ')
  statusBar.appendChild(text)
}

function renderFatalError(rootElement: HTMLElement, message: string): void {
  destroyGrid()
  fatalRetryController?.abort()
  fatalRetryController = new AbortController()
  rootElement.replaceChildren()

  const wrapper = document.createElement('div')
  wrapper.className = 'app-error'

  const title = document.createElement('h2')
  title.textContent = '应用加载失败'

  const desc = document.createElement('p')
  desc.textContent = message

  const retryBtn = document.createElement('button')
  retryBtn.type = 'button'
  retryBtn.className = 'toolbar-btn'
  retryBtn.textContent = '重新加载'
  retryBtn.addEventListener('click', () => {
    void loadAllData()
  }, { once: true, signal: fatalRetryController.signal })

  wrapper.append(title, desc, retryBtn)
  rootElement.appendChild(wrapper)
}

function updateExportButtonsDisabled(): void {
  const csvBtn = document.querySelector<HTMLButtonElement>(EXPORT_CSV_SELECTOR)
  const excelBtn = document.querySelector<HTMLButtonElement>(EXPORT_EXCEL_SELECTOR)
  const canExport = state.top1000Ready && gridApi !== null

  if (csvBtn) {
    csvBtn.disabled = !canExport
  }
  if (excelBtn) {
    excelBtn.disabled = !canExport || state.exportingExcel
    excelBtn.setAttribute('aria-busy', String(state.exportingExcel))
    excelBtn.textContent = state.exportingExcel ? '导出中...' : '导出 Excel'
  }
}

function destroyGrid(): void {
  if (gridApi) {
    gridApi.destroy()
    gridApi = null
  }
}

function ensureGrid(rootElement: HTMLElement): GridApi<DataType> {
  if (gridApi) {
    return gridApi
  }
  fatalRetryController?.abort()
  fatalRetryController = null
  rootElement.replaceChildren()

  const gridOptions: GridOptions<DataType> = {
    theme: themeAlpine,
    localeText: AG_GRID_LOCALE_CN,
    defaultColDef,
    columnDefs,
    loading: true,
    getRowId: params => String(params.data.id),
    ...performanceConfig,
    ...interactionConfig,
  }

  gridApi = createGrid(rootElement, gridOptions)
  return gridApi
}

function isAbortError(error: unknown): boolean {
  return error instanceof DOMException && error.name === 'AbortError'
}

async function retrySitesConfig(): Promise<void> {
  state.sitesError = false
  state.exportError = null
  renderStatusBar()

  try {
    await loadSitesConfig(requestController?.signal)
    gridApi?.refreshCells({ columns: [ACTIONS_COL_ID], force: true })
  }
  catch (error) {
    if (isAbortError(error)) {
      return
    }
    console.error('重试加载站点配置失败:', error)
    state.sitesError = true
  }
  renderStatusBar()
}

async function loadAllData(): Promise<void> {
  const rootElement = document.querySelector<HTMLElement>(ROOT_SELECTOR)
  if (!rootElement) {
    console.error('未找到根元素', ROOT_SELECTOR)
    return
  }

  requestController?.abort()
  const controller = new AbortController()
  requestController = controller

  state.sitesError = false
  state.top1000Ready = false
  state.exportError = null
  state.dataTime = ''
  state.rowCount = 0

  const api = ensureGrid(rootElement)
  api.setGridOption('loading', true)
  renderStatusBar()
  updateExportButtonsDisabled()

  const sitesTask = loadSitesConfig(controller.signal)
    .then(() => {
      if (controller.signal.aborted) {
        return
      }
      state.sitesError = false
      if (state.top1000Ready && gridApi) {
        gridApi.refreshCells({ columns: [ACTIONS_COL_ID], force: true })
      }
      renderStatusBar()
    })
    .catch((error: unknown) => {
      if (isAbortError(error) || controller.signal.aborted) {
        return
      }
      console.error('加载站点配置失败:', error)
      state.sitesError = true
      renderStatusBar()
    })

  const dataTask = fetchTop1000Data(controller.signal)
    .then((data) => {
      if (controller.signal.aborted) {
        return
      }
      state.dataTime = data.time
      state.rowCount = data.items.length
      state.top1000Ready = true
      api.setGridOption('rowData', data.items)
      api.setGridOption('loading', false)
      renderStatusBar()
      updateExportButtonsDisabled()
    })
    .catch((error: unknown) => {
      if (isAbortError(error) || controller.signal.aborted) {
        return
      }
      console.error('加载数据失败:', error)
      state.top1000Ready = false
      renderFatalError(rootElement, '无法加载排行榜数据，请检查网络连接或稍后重试。')
      updateExportButtonsDisabled()
    })

  await Promise.allSettled([sitesTask, dataTask])
}

function setupExportButtons(): void {
  const exportCsvBtn = document.querySelector<HTMLButtonElement>(EXPORT_CSV_SELECTOR)
  const exportExcelBtn = document.querySelector<HTMLButtonElement>(EXPORT_EXCEL_SELECTOR)
  const { signal } = listenerController

  exportCsvBtn?.addEventListener('click', () => {
    if (!gridApi || !state.top1000Ready) {
      return
    }
    state.exportError = null
    try {
      gridApi.exportDataAsCsv({
        fileName: getExportFileName('csv'),
        columnKeys: getExportColumnIds(gridApi),
      })
    }
    catch (error) {
      console.error('导出 CSV 失败:', error)
      state.exportError = '导出 CSV 失败，请重试'
    }
    renderStatusBar()
  }, { signal })

  exportExcelBtn?.addEventListener('click', async () => {
    if (!gridApi || !state.top1000Ready || state.exportingExcel) {
      return
    }
    state.exportError = null
    state.exportingExcel = true
    updateExportButtonsDisabled()
    renderStatusBar()

    try {
      const columnIds = getExportColumnIds(gridApi)
      const { exportGridToExcel } = await import('./utils/excelExport')
      if (!gridApi || !state.top1000Ready || listenerController.signal.aborted) {
        return
      }
      exportGridToExcel(
        gridApi,
        buildExportColumnDefs(columnIds),
        getExportFileName('xlsx'),
      )
    }
    catch (error) {
      if (listenerController.signal.aborted) {
        return
      }
      console.error('导出 Excel 失败:', error)
      state.exportError = '导出 Excel 失败，请重试'
    }
    finally {
      state.exportingExcel = false
      if (!listenerController.signal.aborted) {
        updateExportButtonsDisabled()
        renderStatusBar()
      }
    }
  }, { signal })
}

function handlePageHide(event: PageTransitionEvent): void {
  if (event.persisted) {
    return
  }
  statusRetryController?.abort()
  statusRetryController = null
  fatalRetryController?.abort()
  fatalRetryController = null
  requestController?.abort()
  listenerController.abort()
  destroyGrid()
}

function initApp(): void {
  setupExportButtons()
  updateExportButtonsDisabled()
  window.addEventListener('pagehide', handlePageHide, { signal: listenerController.signal })
  void loadAllData()
}

initApp()
