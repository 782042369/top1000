package storage

import "errors"

// 错误常量
const (
	errDataNotFound        = "数据不存在"
	errSitesNotFound       = "站点数据不存在"
	errRedisNotInitialized = "Redis客户端未初始化"
	errRedisReadFailed     = "从Redis读取数据失败"
	errRedisSaveFailed     = "保存数据到Redis失败"
	errJSONMarshalFailed   = "序列化数据失败"
	errJSONUnmarshalFailed = "解析JSON失败"
	errDataInvalid         = "数据验证失败"
	errCheckExistsFailed   = "检查数据存在性失败"
)

// 哨兵错误，便于 errors.Is 判断并避免热路径重复分配。
var (
	ErrDataNotFound        = errors.New(errDataNotFound)
	ErrSitesNotFound       = errors.New(errSitesNotFound)
	ErrRedisNotInitialized = errors.New(errRedisNotInitialized)
)
