package storage

import (
	"context"
	"fmt"
	"io"
	"log"
	"testing"
	"time"
	"top1000/internal/model"

	"github.com/alicebob/miniredis/v2"
	"github.com/redis/go-redis/v9"
)

func setupBenchStore(mr *miniredis.Miniredis) (*RedisStore, func()) {
	oldClient := redisClient
	oldOut := log.Writer()
	log.SetOutput(io.Discard)
	client := redis.NewClient(&redis.Options{Addr: mr.Addr()})
	redisClient = client
	return NewRedisStore(client), func() {
		_ = client.Close()
		redisClient = oldClient
		log.SetOutput(oldOut)
	}
}

func makeBenchmarkProcessedData(count int) model.ProcessedData {
	items := make([]model.SiteItem, count)
	for i := range items {
		items[i] = model.SiteItem{
			SiteName:    fmt.Sprintf("测试站点_%04d", i+1),
			SiteID:      fmt.Sprintf("%d", 1000+i),
			Duplication: "85.5%",
			Size:        "12.34 GB",
			ID:          i + 1,
		}
	}
	return model.ProcessedData{
		Time:  time.Now().In(shanghaiLocation).Format(timeFormat),
		Items: items,
	}
}

func BenchmarkIsDataExpired1000(b *testing.B) {
	mr, err := miniredis.Run()
	if err != nil {
		b.Fatal(err)
	}
	defer mr.Close()

	store, cleanup := setupBenchStore(mr)
	defer cleanup()
	ctx := context.Background()
	if err := store.SaveData(ctx, makeBenchmarkProcessedData(1000)); err != nil {
		b.Fatal(err)
	}

	b.ReportAllocs()
	for b.Loop() {
		expired, err := store.IsDataExpired(ctx)
		if err != nil || expired {
			b.Fatalf("expired=%v err=%v", expired, err)
		}
	}
}

func BenchmarkLoadData1000(b *testing.B) {
	mr, err := miniredis.Run()
	if err != nil {
		b.Fatal(err)
	}
	defer mr.Close()

	store, cleanup := setupBenchStore(mr)
	defer cleanup()
	ctx := context.Background()
	if err := store.SaveData(ctx, makeBenchmarkProcessedData(1000)); err != nil {
		b.Fatal(err)
	}

	b.ReportAllocs()
	for b.Loop() {
		data, err := store.LoadData(ctx)
		if err != nil || len(data.Items) != 1000 {
			b.Fatalf("err=%v", err)
		}
	}
}
