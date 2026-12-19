import type { ColDef, GridOptions, IRowNode } from 'ag-grid-community'

import type { DataType } from './types'

import { convertSizeToKb, parseDuplication } from './utils'
import { operationRender } from './utils/operationRender'

export const ACTIONS_COL_ID = 'actions'

const sizeKbCache = new WeakMap<DataType, number>()
const duplicationCache = new WeakMap<DataType, number>()

function getCachedSizeKb(node: IRowNode<DataType> | null | undefined, fallback: string | null | undefined): number {
  const data = node?.data
  if (!data) {
    return convertSizeToKb(fallback ?? '')
  }
  const cached = sizeKbCache.get(data)
  if (cached !== undefined) {
    return cached
  }
  const parsed = convertSizeToKb(data.size)
  sizeKbCache.set(data, parsed)
  return parsed
}

function getCachedDuplication(node: IRowNode<DataType> | null | undefined, fallback: string | null | undefined): number {
  const data = node?.data
  if (!data) {
    return parseDuplication(fallback ?? '')
  }
  const cached = duplicationCache.get(data)
  if (cached !== undefined) {
    return cached
  }
  const parsed = parseDuplication(data.duplication)
  duplicationCache.set(data, parsed)
  return parsed
}

export const columnDefs: ColDef<DataType>[] = [
  {
    headerName: '序号',
    field: 'id',
    width: 70,
    pinned: 'left',
    lockPosition: true,
    suppressSizeToFit: true,
  },
  {
    headerName: '名字',
    field: 'siteName',
    filter: true,
    pinned: 'left',
    minWidth: 120,
    width: 150,
  },
  {
    headerName: '资源ID',
    field: 'siteid',
    minWidth: 100,
    width: 100,
  },
  {
    headerName: '重复度',
    field: 'duplication',
    sortable: true,
    comparator: (valueA, valueB, nodeA, nodeB) =>
      getCachedDuplication(nodeA, valueA) - getCachedDuplication(nodeB, valueB),
    minWidth: 100,
    width: 100,
  },
  {
    headerName: '文件大小',
    field: 'size',
    sortable: true,
    comparator: (valueA, valueB, nodeA, nodeB) =>
      getCachedSizeKb(nodeA, valueA) - getCachedSizeKb(nodeB, valueB),
    minWidth: 120,
    width: 120,
  },
  {
    colId: ACTIONS_COL_ID,
    headerName: '操作',
    cellRenderer: operationRender,
    pinned: 'right',
    minWidth: 180,
    width: 180,
    flex: 0,
    lockPosition: true,
    suppressSizeToFit: true,
  },
]

const exportColDefMap = new Map<string, ColDef<DataType>>()
export const DEFAULT_EXPORT_COLUMN_KEYS: string[] = []

for (const colDef of columnDefs) {
  const key = colDef.colId ?? colDef.field
  if (!key || key === ACTIONS_COL_ID) {
    continue
  }
  DEFAULT_EXPORT_COLUMN_KEYS.push(key)
  exportColDefMap.set(key, {
    headerName: colDef.headerName,
    field: colDef.field,
  })
}

export function buildExportColumnDefs(columnIds: string[]): ColDef<DataType>[] {
  const result: ColDef<DataType>[] = []
  for (const id of columnIds) {
    const def = exportColDefMap.get(id)
    if (def) {
      result.push(def)
    }
  }
  return result
}

export const defaultColDef: GridOptions<DataType>['defaultColDef'] = {
  flex: 1,
  sortable: false,
  resizable: true,
}

export const performanceConfig: Pick<GridOptions<DataType>, 'rowBuffer' | 'enableCellTextSelection' | 'domLayout' | 'animateRows'> = {
  rowBuffer: 10,
  enableCellTextSelection: true,
  domLayout: 'normal',
  animateRows: false,
}

export const interactionConfig: Pick<GridOptions<DataType>, 'suppressDragLeaveHidesColumns'> = {
  suppressDragLeaveHidesColumns: true,
}
