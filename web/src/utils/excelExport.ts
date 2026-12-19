import type { ColDef, GridApi } from 'ag-grid-community'

import { createGrid } from 'ag-grid-community'
import { ExcelExportModule, LicenseManager } from 'ag-grid-enterprise'

import type { DataType } from '@/types'

const ENTERPRISE_LICENSE_KEY = '[v3][RELEASE][0102]_NDg2Njc4MzY3MDgzNw==16d78ca762fb5d2ff740aed081e2af7b'
const XLSX_MIME_TYPE = 'application/vnd.openxmlformats-officedocument.spreadsheetml.sheet'
const OBJECT_URL_REVOKE_DELAY_MS = 1000

let licenseInitialized = false

function ensureLicenseInitialized(): void {
  if (!licenseInitialized) {
    LicenseManager.setLicenseKey(ENTERPRISE_LICENSE_KEY)
    licenseInitialized = true
  }
}

function triggerBlobDownload(blob: Blob, fileName: string): void {
  const url = URL.createObjectURL(blob)
  const link = document.createElement('a')
  link.href = url
  link.download = fileName
  link.style.display = 'none'
  document.body.appendChild(link)
  try {
    link.click()
  }
  finally {
    link.remove()
    window.setTimeout(() => {
      URL.revokeObjectURL(url)
    }, OBJECT_URL_REVOKE_DELAY_MS)
  }
}

export function exportGridToExcel(
  sourceApi: GridApi<DataType>,
  exportColumnDefs: ColDef<DataType>[],
  fileName: string,
): void {
  ensureLicenseInitialized()

  const rows: DataType[] = []
  sourceApi.forEachNodeAfterFilterAndSort((node) => {
    if (node.data) {
      rows.push(node.data)
    }
  })

  const tempContainer = document.createElement('div')
  const tempApi = createGrid<DataType>(
    tempContainer,
    {
      columnDefs: exportColumnDefs,
      rowData: rows,
    },
    {
      modules: [ExcelExportModule],
    },
  )

  try {
    const excelData = tempApi.getDataAsExcel({ fileName })
    if (!excelData) {
      throw new Error('生成 Excel 文件失败')
    }
    const blob = excelData instanceof Blob
      ? excelData
      : new Blob([excelData], { type: XLSX_MIME_TYPE })
    triggerBlobDownload(blob, fileName)
  }
  finally {
    tempApi.destroy()
  }
}
