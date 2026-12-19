package storage

import "errors"

// 错误常量
const (
	errDataNotFound        = "数据不存在"
	errSitesNotFound       = "站点数据不存在"
	errStoreNotInitialized = "SQLite存储未初始化"
	errStoreReadFailed     = "从SQLite读取数据失败"
	errStoreSaveFailed     = "保存数据到SQLite失败"
	errJSONMarshalFailed   = "序列化数据失败"
	errJSONUnmarshalFailed = "解析JSON失败"
	errDataInvalid         = "数据验证失败"
	errCheckExistsFailed   = "检查数据存在性失败"
)

// 哨兵错误，便于 errors.Is 判断并避免热路径重复分配。
var (
	ErrDataNotFound        = errors.New(errDataNotFound)
	ErrSitesNotFound       = errors.New(errSitesNotFound)
	ErrStoreNotInitialized = errors.New(errStoreNotInitialized)
)
