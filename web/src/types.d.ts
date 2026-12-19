/** 种子详情 */
export interface DataType {
  /** 站点名称 */
  siteName: string
  /** 资源ID */
  siteid: string
  /** 重复度 */
  duplication: string
  /** 文件大小 */
  size: string
  /** 序号 */
  id: number
}

/** Top1000 接口返回 */
export interface ResDataType {
  /** 种子列表 */
  items: DataType[]
  /** 更新时间 */
  time: string
}

/** 站点配置项 */
export interface SiteConfig {
  id: number
  site: string
  nickname: string
  base_url: string
  download_page: string
  details_page: string
  is_https: number
  cookie_required: number
}

/** 站点列表接口返回 */
export interface SitesApiResponse {
  data?: {
    sites?: SiteConfig[]
  }
}
