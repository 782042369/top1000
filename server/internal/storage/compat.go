package storage

import (
	"context"
	"fmt"
	"log"
	"sync"

	"github.com/redis/go-redis/v9"
	"top1000/internal/config"
)

var (
	redisMu     sync.Mutex
	redisClient *redis.Client
)

// InitRedis 初始化 Redis 连接
func InitRedis() (*RedisStore, error) {
	cfg := config.Get()
	log.Printf("正在连接Redis: %s (DB: %d)", cfg.RedisAddr, cfg.RedisDB)

	client := redis.NewClient(&redis.Options{
		Addr:                  cfg.RedisAddr,
		Password:              cfg.RedisPassword,
		DB:                    cfg.RedisDB,
		DialTimeout:           dialTimeout,
		ReadTimeout:           readTimeout,
		WriteTimeout:          writeTimeout,
		PoolTimeout:           poolTimeout,
		PoolSize:              poolSize,
		MinIdleConns:          minIdleConns,
		ConnMaxIdleTime:       connMaxIdleTime,
		ConnMaxLifetime:       connMaxLifetime,
		MaxRetries:            maxRetries,
		ContextTimeoutEnabled: true,
	})

	ctx, cancel := context.WithTimeout(context.Background(), dialTimeout)
	defer cancel()

	if err := client.Ping(ctx).Err(); err != nil {
		_ = client.Close()
		log.Printf("Redis连接失败: %v", err)
		return nil, fmt.Errorf("Redis连接失败: %w", err)
	}

	redisMu.Lock()
	oldClient := redisClient
	redisClient = client
	redisMu.Unlock()

	if oldClient != nil {
		_ = oldClient.Close()
	}

	store := NewRedisStore(client)

	log.Println("Redis连接成功")
	return store, nil
}

// CloseRedis 关闭 Redis 连接
func CloseRedis() error {
	redisMu.Lock()
	client := redisClient
	redisClient = nil
	redisMu.Unlock()

	if client != nil {
		return client.Close()
	}
	return nil
}
