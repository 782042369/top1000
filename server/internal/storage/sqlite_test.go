package storage

import (
	"context"
	"encoding/json"
	"errors"
	"path/filepath"
	"sync"
	"testing"
	"time"
	"top1000/internal/config"
	"top1000/internal/model"
)

func setupTestSQLiteStore(t *testing.T) *SQLiteStore {
	t.Helper()
	dbPath := filepath.Join(t.TempDir(), "nested", "top1000.db")
	store, err := InitSQLite(dbPath)
	if err != nil {
		t.Fatalf("InitSQLite() error = %v", err)
	}
	t.Cleanup(func() {
		_ = CloseSQLite()
	})
	return store
}

func makeSampleData(dataTime string) model.ProcessedData {
	return model.ProcessedData{
		Time: dataTime,
		Items: []model.SiteItem{
			{
				SiteName:    "测试站点",
				SiteID:      "1001",
				Duplication: "85.5%",
				Size:        "12.34 GB",
				ID:          1,
			},
		},
	}
}

func TestInitAndCloseSQLite(t *testing.T) {
	store := setupTestSQLiteStore(t)
	if store == nil || store.db == nil {
		t.Fatal("InitSQLite() 返回空 store")
	}

	var mode string
	if err := store.db.QueryRow(`PRAGMA journal_mode;`).Scan(&mode); err != nil {
		t.Fatalf("查询 journal_mode 失败: %v", err)
	}
	if mode != "wal" {
		t.Fatalf("journal_mode = %q, want wal", mode)
	}

	// 并发 CloseSQLite 无竞态
	var wg sync.WaitGroup
	for range 8 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			_ = CloseSQLite()
		}()
	}
	wg.Wait()
}

func TestSQLiteDataStoreLifecycle(t *testing.T) {
	store := setupTestSQLiteStore(t)
	ctx := context.Background()

	exists, err := store.DataExists(ctx)
	if err != nil || exists {
		t.Fatalf("初始 DataExists = (%v, %v), want (false, nil)", exists, err)
	}
	if _, err := store.LoadData(ctx); !errors.Is(err, ErrDataNotFound) {
		t.Fatalf("初始 LoadData err = %v, want ErrDataNotFound", err)
	}
	if _, err := store.LoadDataRaw(ctx); !errors.Is(err, ErrDataNotFound) {
		t.Fatalf("初始 LoadDataRaw err = %v, want ErrDataNotFound", err)
	}

	freshTime := time.Now().In(shanghaiLocation).Format(timeFormat)
	sample := makeSampleData(freshTime)
	if err := store.SaveData(ctx, sample); err != nil {
		t.Fatalf("SaveData() error = %v", err)
	}

	exists, err = store.DataExists(ctx)
	if err != nil || !exists {
		t.Fatalf("保存后 DataExists = (%v, %v), want (true, nil)", exists, err)
	}

	loaded, err := store.LoadData(ctx)
	if err != nil {
		t.Fatalf("LoadData() error = %v", err)
	}
	if loaded.Time != freshTime || len(loaded.Items) != 1 || loaded.Items[0].SiteName != "测试站点" {
		t.Fatalf("LoadData() 结果不匹配: %+v", loaded)
	}

	raw, err := store.LoadDataRaw(ctx)
	if err != nil || !json.Valid(raw) {
		t.Fatalf("LoadDataRaw() = (%q, %v)", raw, err)
	}

	expired, err := store.IsDataExpired(ctx)
	if err != nil || expired {
		t.Fatalf("新鲜数据 IsDataExpired = (%v, %v), want (false, nil)", expired, err)
	}

	// 覆盖写入过期时间，验证 upsert 与过期判断
	oldTime := time.Now().In(shanghaiLocation).Add(-(config.DefaultDataExpire + time.Hour)).Format(timeFormat)
	if err := store.SaveData(ctx, makeSampleData(oldTime)); err != nil {
		t.Fatalf("SaveData(old) error = %v", err)
	}
	expired, err = store.IsDataExpired(ctx)
	if err != nil || !expired {
		t.Fatalf("过期数据 IsDataExpired = (%v, %v), want (true, nil)", expired, err)
	}

	// 非法数据应拒绝保存
	if err := store.SaveData(ctx, model.ProcessedData{}); err == nil {
		t.Fatal("非法数据 SaveData 应返回错误")
	}
}

func TestSQLiteSitesStoreAndTTL(t *testing.T) {
	store := setupTestSQLiteStore(t)
	ctx := context.Background()

	exists, err := store.SitesDataExists(ctx)
	if err != nil || exists {
		t.Fatalf("初始 SitesDataExists = (%v, %v), want (false, nil)", exists, err)
	}
	if _, err := store.LoadSitesData(ctx); !errors.Is(err, ErrSitesNotFound) {
		t.Fatalf("初始 LoadSitesData err = %v, want ErrSitesNotFound", err)
	}

	for _, bad := range []json.RawMessage{nil, json.RawMessage(``), json.RawMessage(`null`), json.RawMessage(`{bad`)} {
		if err := store.SaveSitesData(ctx, bad); err == nil {
			t.Fatalf("SaveSitesData(%q) 应拒绝非法 JSON", bad)
		}
	}

	payload := json.RawMessage(`{"ret":200,"data":{"sites":[{"id":1}]}}`)
	if err := store.SaveSitesData(ctx, payload); err != nil {
		t.Fatalf("SaveSitesData() error = %v", err)
	}

	exists, err = store.SitesDataExists(ctx)
	if err != nil || !exists {
		t.Fatalf("保存后 SitesDataExists = (%v, %v), want (true, nil)", exists, err)
	}

	loaded, err := store.LoadSitesData(ctx)
	if err != nil || string(loaded) != string(payload) {
		t.Fatalf("LoadSitesData() = (%q, %v), want %q", loaded, err, payload)
	}

	// 人为将 expires_at 设为过去，验证过期后自动视为不存在
	if _, err := store.db.ExecContext(ctx, `UPDATE kv_store SET expires_at = ? WHERE key = ?`, time.Now().Unix()-1, config.DefaultSitesKey); err != nil {
		t.Fatalf("更新 expires_at 失败: %v", err)
	}
	exists, err = store.SitesDataExists(ctx)
	if err != nil || exists {
		t.Fatalf("TTL过期后 SitesDataExists = (%v, %v), want (false, nil)", exists, err)
	}
	if _, err := store.LoadSitesData(ctx); !errors.Is(err, ErrSitesNotFound) {
		t.Fatalf("TTL过期后 LoadSitesData err = %v, want ErrSitesNotFound", err)
	}
}

func TestSQLiteCorruptAndNilSafety(t *testing.T) {
	ctx := context.Background()
	var nilStore *SQLiteStore
	emptyStore := &SQLiteStore{}
	for _, s := range []*SQLiteStore{nilStore, emptyStore} {
		if _, err := s.LoadData(ctx); !errors.Is(err, ErrStoreNotInitialized) {
			t.Fatalf("LoadData err=%v, want ErrStoreNotInitialized", err)
		}
		if _, err := s.LoadDataRaw(ctx); !errors.Is(err, ErrStoreNotInitialized) {
			t.Fatalf("LoadDataRaw err=%v, want ErrStoreNotInitialized", err)
		}
		if _, err := s.DataExists(ctx); !errors.Is(err, ErrStoreNotInitialized) {
			t.Fatalf("DataExists err=%v, want ErrStoreNotInitialized", err)
		}
		if err := s.SaveSitesData(ctx, json.RawMessage(`{}`)); !errors.Is(err, ErrStoreNotInitialized) {
			t.Fatalf("SaveSitesData err=%v, want ErrStoreNotInitialized", err)
		}
		if expired, err := s.IsDataExpired(ctx); err != nil || !expired {
			t.Fatalf("未初始化 IsDataExpired = (%v, %v), want (true, nil)", expired, err)
		}
	}

	store := setupTestSQLiteStore(t)
	if _, err := store.db.ExecContext(ctx, upsertSQL, config.DefaultDataKey, []byte(`{not-json`), "bad-time", 0, time.Now().Unix()); err != nil {
		t.Fatal(err)
	}
	if _, err := store.LoadDataRaw(ctx); err == nil {
		t.Fatal("损坏 JSON 的 LoadDataRaw 应报错")
	}
	if expired, err := store.IsDataExpired(ctx); err != nil || !expired {
		t.Fatalf("损坏时间的 IsDataExpired = (%v, %v), want (true, nil)", expired, err)
	}

	// 更新锁 CAS
	if !store.TryLockUpdate() || store.TryLockUpdate() || !store.IsUpdating() {
		t.Fatal("TryLockUpdate 状态异常")
	}
	store.SetUpdating(false)
	if !store.TryLockSitesUpdate() || store.TryLockSitesUpdate() || !store.IsSitesUpdating() {
		t.Fatal("TryLockSitesUpdate 状态异常")
	}
	store.SetSitesUpdating(false)
}
