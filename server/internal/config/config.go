package config

import (
	"os"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"
)

// envParser 泛型环境变量解析器类型
type envParser[T any] func(string) (T, bool)

// getEnvGeneric 通用泛型环境变量解析函数
func getEnvGeneric[T any](key string, defaultValue T, parser envParser[T]) T {
	value := os.Getenv(key)
	if value == "" {
		return defaultValue
	}

	result, ok := parser(value)
	if !ok {
		return defaultValue
	}
	return result
}

// 默认值常量
const (
	DefaultPort        = "7066"
	DefaultWebDistDir  = "./web-dist"
	DefaultAPIURL      = "https://api.iyuu.cn/top1000.php"
	DefaultDataExpire  = 24 * time.Hour  // 数据过期检测阈值
	DefaultRedisDB     = 0               // Redis数据库编号
	DefaultRedisKey    = "top1000:data"  // Redis key（Top1000数据）
	DefaultSitesKey    = "top1000:sites" // Redis key（站点数据）
	DefaultSitesExpire = 24 * time.Hour  // 站点数据过期时间
)

// Config 应用程序配置（只保留必须从环境变量读取的配置）
type Config struct {
	RedisAddr          string // Redis地址（必须配置）
	RedisPassword      string // Redis密码（必须配置）
	RedisDB            int    // Redis数据库编号（可选，默认0）
	IYYUSign           string // IYUU签名（可选，用于调用站点API）
	InsecureSkipVerify bool   // 跳过TLS证书验证（可选，仅用于证书过期等异常情况）
}

var (
	appConfig atomic.Pointer[Config]
	initOnce  sync.Once
)

// Load 加载配置（单例模式，并发安全）
func Load() *Config {
	if cfg := appConfig.Load(); cfg != nil {
		return cfg
	}

	initOnce.Do(func() {
		if appConfig.Load() != nil {
			return
		}
		cfg := &Config{
			RedisAddr:     strings.TrimSpace(os.Getenv("REDIS_ADDR")),
			RedisPassword: os.Getenv("REDIS_PASSWORD"),
			RedisDB: getEnvGeneric("REDIS_DB", DefaultRedisDB, func(s string) (int, bool) {
				i, err := strconv.Atoi(strings.TrimSpace(s))
				return i, err == nil && i >= 0
			}),
			IYYUSign: os.Getenv("IYUU_SIGN"),
			InsecureSkipVerify: getEnvGeneric("INSECURE_SKIP_VERIFY", false, func(s string) (bool, bool) {
				switch strings.ToLower(strings.TrimSpace(s)) {
				case "true", "1", "yes":
					return true, true
				case "false", "0", "no":
					return false, true
				default:
					return false, false
				}
			}),
		}
		appConfig.Store(cfg)
	})
	return appConfig.Load()
}

// ValidationError 配置验证错误（收集所有错误）
type ValidationError struct {
	errors []string
}

// Error 实现 error 接口
func (e *ValidationError) Error() string {
	if e == nil || len(e.errors) == 0 {
		return ""
	}
	return "配置验证失败: " + strings.Join(e.errors, "、")
}

// Validate 验证配置的有效性（返回所有错误）
func Validate() error {
	cfg := Get()
	var errs ValidationError

	if cfg.RedisAddr == "" {
		errs.errors = append(errs.errors, "REDIS_ADDR")
	}
	if cfg.RedisPassword == "" {
		errs.errors = append(errs.errors, "REDIS_PASSWORD")
	}

	if len(errs.errors) > 0 {
		return &errs
	}
	return nil
}

// Get 获取配置实例（并发安全）
func Get() *Config {
	return Load()
}
