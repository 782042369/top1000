package storage

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	_ "modernc.org/sqlite"
	"top1000/internal/config"
	"top1000/internal/model"
)

const (
	initTimeout = 10 * time.Second

	// 时间格式常量
	timeFormat           = "2006-01-02 15:04:05" // 数据时间字段格式
	asiaShanghaiTimezone = "Asia/Shanghai"

	createTableSQL = `
CREATE TABLE IF NOT EXISTS kv_store (
	key TEXT PRIMARY KEY,
	value BLOB NOT NULL,
	data_time TEXT NOT NULL DEFAULT '',
	expires_at INTEGER NOT NULL DEFAULT 0,
	updated_at INTEGER NOT NULL
);`

	selectValueSQL    = `SELECT value FROM kv_store WHERE key = ? AND (expires_at = 0 OR expires_at > ?)`
	selectDataTimeSQL = `SELECT data_time FROM kv_store WHERE key = ? AND (expires_at = 0 OR expires_at > ?)`
	selectExistsSQL   = `SELECT 1 FROM kv_store WHERE key = ? AND (expires_at = 0 OR expires_at > ?) LIMIT 1`
	upsertSQL         = `
INSERT INTO kv_store (key, value, data_time, expires_at, updated_at)
VALUES (?, ?, ?, ?, ?)
ON CONFLICT(key) DO UPDATE SET
	value = excluded.value,
	data_time = excluded.data_time,
	expires_at = excluded.expires_at,
	updated_at = excluded.updated_at;`
)

var (
	shanghaiLocation = time.FixedZone(asiaShanghaiTimezone, 8*60*60)
	jsonNullLiteral  = []byte("null")

	sqliteMu sync.Mutex
	sqliteDB *sql.DB
)

// SQLiteStore SQLite 实现（DataStore + SitesStore + UpdateLock）
type SQLiteStore struct {
	db *sql.DB

	// Top1000 数据更新锁
	isUpdating atomic.Bool

	// 站点数据更新锁
	isSitesUpdating atomic.Bool
}

// InitSQLite 初始化 SQLite 数据库连接并建表（并发安全，自动创建父目录）。
func InitSQLite(dbPath string) (*SQLiteStore, error) {
	trimmed := strings.TrimSpace(dbPath)
	if trimmed == "" {
		trimmed = config.DefaultSQLitePath
	}

	if err := ensureParentDir(trimmed); err != nil {
		return nil, fmt.Errorf("创建SQLite数据目录失败: %w", err)
	}

	log.Printf("正在初始化SQLite: %s", trimmed)
	db, err := sql.Open("sqlite", trimmed)
	if err != nil {
		return nil, fmt.Errorf("打开SQLite失败: %w", err)
	}

	// 单进程内嵌数据库 + 内存快照缓存：限制单连接可消除 SQLITE_BUSY 写冲突并确保 PRAGMA 一致。
	db.SetMaxOpenConns(1)
	db.SetMaxIdleConns(1)

	ctx, cancel := context.WithTimeout(context.Background(), initTimeout)
	defer cancel()

	if err := configureAndMigrate(ctx, db); err != nil {
		_ = db.Close()
		return nil, err
	}

	sqliteMu.Lock()
	oldDB := sqliteDB
	sqliteDB = db
	sqliteMu.Unlock()

	if oldDB != nil {
		_ = oldDB.Close()
	}

	log.Println("SQLite初始化成功")
	return NewSQLiteStore(db), nil
}

// CloseSQLite 关闭全局 SQLite 数据库连接。
func CloseSQLite() error {
	sqliteMu.Lock()
	db := sqliteDB
	sqliteDB = nil
	sqliteMu.Unlock()

	if db != nil {
		return db.Close()
	}
	return nil
}

func ensureParentDir(dbPath string) error {
	if dbPath == ":memory:" || strings.HasPrefix(dbPath, "file::memory:") {
		return nil
	}
	if strings.HasPrefix(dbPath, "file:") {
		// 对 file: URI 不盲目 MkdirAll；让 SQLite 自行解析
		return nil
	}
	dir := filepath.Dir(dbPath)
	if dir == "." || dir == "" {
		return nil
	}
	return os.MkdirAll(dir, 0o755)
}

func configureAndMigrate(ctx context.Context, db *sql.DB) error {
	pragmas := []string{
		`PRAGMA journal_mode = WAL;`,
		`PRAGMA synchronous = NORMAL;`,
		`PRAGMA busy_timeout = 5000;`,
	}
	for _, stmt := range pragmas {
		if _, err := db.ExecContext(ctx, stmt); err != nil {
			return fmt.Errorf("执行SQLite配置失败 (%s): %w", stmt, err)
		}
	}
	if _, err := db.ExecContext(ctx, createTableSQL); err != nil {
		return fmt.Errorf("初始化SQLite表结构失败: %w", err)
	}
	if err := db.PingContext(ctx); err != nil {
		return fmt.Errorf("SQLite健康检查失败: %w", err)
	}
	return nil
}

// NewSQLiteStore 创建 SQLite 存储实例。
func NewSQLiteStore(db *sql.DB) *SQLiteStore {
	return &SQLiteStore{db: db}
}

func (s *SQLiteStore) ready() bool {
	return s != nil && s.db != nil
}

func (s *SQLiteStore) readJSONBytes(ctx context.Context, key string, notFoundErr error) ([]byte, error) {
	if !s.ready() {
		return nil, ErrStoreNotInitialized
	}

	var value []byte
	err := s.db.QueryRowContext(ctx, selectValueSQL, key, time.Now().Unix()).Scan(&value)
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return nil, notFoundErr
		}
		return nil, fmt.Errorf("%s: %w", errStoreReadFailed, err)
	}

	return value, nil
}

func (s *SQLiteStore) writeJSONBytes(ctx context.Context, key string, payload []byte, dataTime string, ttl time.Duration) error {
	if !s.ready() {
		return ErrStoreNotInitialized
	}

	now := time.Now()
	var expiresAt int64
	if ttl > 0 {
		expiresAt = now.Add(ttl).Unix()
	}

	if _, err := s.db.ExecContext(ctx, upsertSQL, key, payload, dataTime, expiresAt, now.Unix()); err != nil {
		return fmt.Errorf("%s: %w", errStoreSaveFailed, err)
	}

	return nil
}

func (s *SQLiteStore) keyExists(ctx context.Context, key string) (bool, error) {
	if !s.ready() {
		return false, ErrStoreNotInitialized
	}

	var dummy int
	err := s.db.QueryRowContext(ctx, selectExistsSQL, key, time.Now().Unix()).Scan(&dummy)
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return false, nil
		}
		return false, fmt.Errorf("%s: %w", errCheckExistsFailed, err)
	}

	return true, nil
}

func isValidNonNullJSON(data []byte) bool {
	trimmed := bytes.TrimSpace(data)
	if len(trimmed) == 0 || bytes.Equal(trimmed, jsonNullLiteral) {
		return false
	}
	return json.Valid(trimmed)
}

// IsDataTimeExpired 根据北京时间字符串判断 Top1000 数据是否过期（解析失败视为过期）。
func IsDataTimeExpired(dataTime string) bool {
	parsed, err := time.ParseInLocation(timeFormat, dataTime, shanghaiLocation)
	if err != nil {
		return true
	}
	return time.Since(parsed) > config.DefaultDataExpire
}

// ===== DataStore 接口实现 =====

// LoadDataRaw 直接读取 SQLite 中 Top1000 原始 JSON 字节（避免调用方重复反序列化和序列化）。
func (s *SQLiteStore) LoadDataRaw(ctx context.Context) (json.RawMessage, error) {
	jsonData, err := s.readJSONBytes(ctx, config.DefaultDataKey, ErrDataNotFound)
	if err != nil {
		return nil, err
	}
	if !isValidNonNullJSON(jsonData) {
		return nil, fmt.Errorf("%s: invalid JSON payload", errJSONUnmarshalFailed)
	}
	return json.RawMessage(jsonData), nil
}

// LoadData 加载数据
func (s *SQLiteStore) LoadData(ctx context.Context) (*model.ProcessedData, error) {
	jsonData, err := s.readJSONBytes(ctx, config.DefaultDataKey, ErrDataNotFound)
	if err != nil {
		return nil, err
	}

	var data model.ProcessedData
	if err := json.Unmarshal(jsonData, &data); err != nil {
		return nil, fmt.Errorf("%s: %w", errJSONUnmarshalFailed, err)
	}

	log.Printf("从SQLite加载数据成功（共 %d 条记录）", len(data.Items))
	return &data, nil
}

// SaveData 保存数据
func (s *SQLiteStore) SaveData(ctx context.Context, data model.ProcessedData) error {
	if err := data.Validate(); err != nil {
		log.Printf("数据验证失败，拒绝保存: %v", err)
		return fmt.Errorf("%s: %w", errDataInvalid, err)
	}

	jsonData, err := json.Marshal(data)
	if err != nil {
		return fmt.Errorf("%s: %w", errJSONMarshalFailed, err)
	}

	// 不设置TTL，过期判断基于 data_time 字段
	if err := s.writeJSONBytes(ctx, config.DefaultDataKey, jsonData, data.Time, 0); err != nil {
		log.Printf("保存数据到SQLite失败: %v", err)
		return err
	}

	log.Printf("数据已保存到SQLite（过期判断基于数据time字段，共 %d 条记录）", len(data.Items))
	return nil
}

// DataExists 检查数据是否存在
func (s *SQLiteStore) DataExists(ctx context.Context) (bool, error) {
	return s.keyExists(ctx, config.DefaultDataKey)
}

// IsDataExpired 检查数据是否过期（直接查询 data_time 列，无需读取 JSON 大字段）。
func (s *SQLiteStore) IsDataExpired(ctx context.Context) (bool, error) {
	if !s.ready() {
		return true, nil
	}

	var rawTime string
	err := s.db.QueryRowContext(ctx, selectDataTimeSQL, config.DefaultDataKey, time.Now().Unix()).Scan(&rawTime)
	if err != nil {
		if !errors.Is(err, sql.ErrNoRows) {
			log.Printf("检查数据过期时读取失败: %v", err)
		}
		return true, nil
	}

	dataTime, err := time.ParseInLocation(timeFormat, rawTime, shanghaiLocation)
	if err != nil {
		log.Printf("解析数据时间失败: %v", err)
		return true, nil
	}

	age := time.Since(dataTime)
	isExpired := age > config.DefaultDataExpire

	logDataStatus(rawTime, age.Round(time.Minute), isExpired, config.DefaultDataExpire)
	return isExpired, nil
}

// ===== SitesStore 接口实现 =====

// LoadSitesData 加载站点数据
func (s *SQLiteStore) LoadSitesData(ctx context.Context) (json.RawMessage, error) {
	jsonData, err := s.readJSONBytes(ctx, config.DefaultSitesKey, ErrSitesNotFound)
	if err != nil {
		return nil, err
	}

	if !isValidNonNullJSON(jsonData) {
		return nil, fmt.Errorf("%s: invalid JSON payload", errJSONUnmarshalFailed)
	}

	log.Printf("从SQLite加载站点数据成功")
	return json.RawMessage(jsonData), nil
}

// SaveSitesData 保存站点数据
func (s *SQLiteStore) SaveSitesData(ctx context.Context, data json.RawMessage) error {
	if !isValidNonNullJSON(data) {
		return fmt.Errorf("%s: invalid JSON payload", errJSONUnmarshalFailed)
	}

	ttl := config.DefaultSitesExpire
	if err := s.writeJSONBytes(ctx, config.DefaultSitesKey, []byte(data), "", ttl); err != nil {
		log.Printf("保存站点数据到SQLite失败: %v", err)
		return err
	}

	log.Printf("站点数据已保存到SQLite（TTL: %v）", ttl)
	return nil
}

// SitesDataExists 检查站点数据是否存在
func (s *SQLiteStore) SitesDataExists(ctx context.Context) (bool, error) {
	return s.keyExists(ctx, config.DefaultSitesKey)
}

// ===== UpdateLock 接口实现 =====

// IsUpdating 检查是否正在更新
func (s *SQLiteStore) IsUpdating() bool {
	return s.isUpdating.Load()
}

// SetUpdating 设置更新标记
func (s *SQLiteStore) SetUpdating(updating bool) {
	s.isUpdating.Store(updating)
}

// TryLockUpdate 以原子 CAS 方式尝试获取 Top1000 更新锁。
func (s *SQLiteStore) TryLockUpdate() bool {
	return s.isUpdating.CompareAndSwap(false, true)
}

// IsSitesUpdating 检查是否正在更新站点数据
func (s *SQLiteStore) IsSitesUpdating() bool {
	return s.isSitesUpdating.Load()
}

// SetSitesUpdating 设置站点数据更新标记
func (s *SQLiteStore) SetSitesUpdating(updating bool) {
	s.isSitesUpdating.Store(updating)
}

// TryLockSitesUpdate 以原子 CAS 方式尝试获取站点更新锁。
func (s *SQLiteStore) TryLockSitesUpdate() bool {
	return s.isSitesUpdating.CompareAndSwap(false, true)
}

// logDataStatus 记录数据状态日志
func logDataStatus(dataTime string, age time.Duration, isExpired bool, threshold time.Duration) {
	if isExpired {
		log.Printf("数据过期了（数据时间: %v, 距今: %v，阈值: %v）", dataTime, age, threshold)
	} else {
		log.Printf("数据还新鲜（数据时间: %v, 距今: %v）", dataTime, age)
	}
}
