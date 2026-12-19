package storage

import (
	"context"
	"fmt"
	"io"
	"log"
	"path/filepath"
	"testing"
	"time"
	"top1000/internal/model"
)

func setupBenchStore(b *testing.B) (*SQLiteStore, func()) {
	b.Helper()
	oldOut := log.Writer()
	log.SetOutput(io.Discard)
	store, err := InitSQLite(filepath.Join(b.TempDir(), "bench.db"))
	if err != nil {
		log.SetOutput(oldOut)
		b.Fatal(err)
	}
	return store, func() {
		_ = CloseSQLite()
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
	store, cleanup := setupBenchStore(b)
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
	store, cleanup := setupBenchStore(b)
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

func BenchmarkLoadDataRaw1000(b *testing.B) {
	store, cleanup := setupBenchStore(b)
	defer cleanup()
	ctx := context.Background()
	if err := store.SaveData(ctx, makeBenchmarkProcessedData(1000)); err != nil {
		b.Fatal(err)
	}

	b.ReportAllocs()
	for b.Loop() {
		raw, err := store.LoadDataRaw(ctx)
		if err != nil || len(raw) == 0 {
			b.Fatalf("err=%v", err)
		}
	}
}
