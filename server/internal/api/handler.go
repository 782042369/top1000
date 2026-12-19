package api

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net/http"
	"net/url"
	"sync/atomic"
	"time"

	"github.com/gofiber/fiber/v2"
	"top1000/internal/config"
	"top1000/internal/crawler"
	"top1000/internal/httpclient"
	"top1000/internal/model"
	"top1000/internal/storage"
)

const (
	dataUpdateLogPrefix  = "Top1000"
	sitesUpdateLogPrefix = "Sites"

	defaultAPITimeout       = 15 * time.Second
	defaultRefreshTimeout   = 22 * time.Second // 对齐 crawler 2 次尝试 + 退避的预加载预算
	defaultSitesHTTPTimeout = 5 * time.Second
	maxSitesResponseBytes   = 16 << 20 // 16 MiB，避免异常上游响应打满内存

	top1000CacheTTL  = 1 * time.Minute
	sitesCacheTTL    = 5 * time.Minute
	staleFallbackTTL = 5 * time.Second

	top1000CacheControl = "public, max-age=60"
	sitesCacheControl   = "public, max-age=3600"

	contentTypeJSONUTF8 = "application/json; charset=utf-8"
	dataTimeLayout      = "2006-01-02 15:04:05"
	sitesBaseURL        = "https://api.iyuu.cn/index.php"

	flightKeyTop1000 = "top1000"
	flightKeySites   = "sites"
)

var shanghaiLocation = time.FixedZone("Asia/Shanghai", 8*60*60)

// Handler API 处理器（依赖注入模式）
type Handler struct {
	store      storage.DataStore
	sitesStore storage.SitesStore
	lock       storage.UpdateLock
	crawler    Crawler
	sites      SitesFetcher
	getConfig  func() *config.Config
	now        func() time.Time
	baseCtx    context.Context

	top1000Cache atomic.Pointer[cachedResponse]
	sitesCache   atomic.Pointer[cachedResponse]
	flights      singleflightGroup[*cachedResponse]
}

// Crawler 爬虫接口（小而专注）
// 定义爬虫的核心能力，方便测试和替换实现
type Crawler interface {
	// FetchWithContext 带 context 的数据爬取
	FetchWithContext(ctx context.Context) (*model.ProcessedData, error)
}

// SitesFetcher 站点数据抓取接口
type SitesFetcher interface {
	FetchSitesData(ctx context.Context, sign string) (json.RawMessage, error)
}

// rawDataLoader 可选接口（如 *storage.SQLiteStore），允许直接读取原始 JSON 字节避免反序列化再序列化。
type rawDataLoader interface {
	LoadDataRaw(ctx context.Context) (json.RawMessage, error)
}

// NewHandler 创建 Handler 实例（依赖注入）
func NewHandler(store storage.DataStore, sitesStore storage.SitesStore, lock storage.UpdateLock) *Handler {
	return newHandler(store, sitesStore, lock, crawler.NewFetcher(), &defaultSitesFetcher{getConfig: config.Get}, config.Get)
}

// SetBaseContext 设置后台刷新任务的父 context，使优雅停机时可及时取消在途回源。
func (h *Handler) SetBaseContext(ctx context.Context) {
	if ctx == nil {
		h.baseCtx = context.Background()
		return
	}
	h.baseCtx = ctx
}

func (h *Handler) bgContext() context.Context {
	if h.baseCtx != nil {
		return h.baseCtx
	}
	return context.Background()
}

func (h *Handler) currentTime() time.Time {
	if h.now != nil {
		return h.now()
	}
	return time.Now()
}

func newHandler(
	store storage.DataStore,
	sitesStore storage.SitesStore,
	lock storage.UpdateLock,
	crawler Crawler,
	sites SitesFetcher,
	getConfig func() *config.Config,
) *Handler {
	return &Handler{
		store:      store,
		sitesStore: sitesStore,
		lock:       lock,
		crawler:    crawler,
		sites:      sites,
		getConfig:  getConfig,
		now:        time.Now,
		baseCtx:    context.Background(),
	}
}

type defaultSitesFetcher struct {
	getConfig func() *config.Config
}

func (f *defaultSitesFetcher) httpClient(ctx context.Context, insecureSkipVerify bool) *http.Client {
	return httpclient.NewPooled(ctx, defaultSitesHTTPTimeout, insecureSkipVerify)
}

func (f *defaultSitesFetcher) FetchSitesData(ctx context.Context, sign string) (json.RawMessage, error) {
	apiURL := buildSitesAPIURL(sign)
	client := f.httpClient(ctx, f.getConfig().InsecureSkipVerify)

	req, err := http.NewRequestWithContext(ctx, http.MethodGet, apiURL, nil)
	if err != nil {
		return nil, fmt.Errorf("创建HTTP请求失败: %w", sanitizeURLError(err))
	}

	resp, err := client.Do(req)
	if err != nil {
		return nil, fmt.Errorf("请求失败: %w", sanitizeURLError(err))
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("站点API返回错误状态码: %d", resp.StatusCode)
	}

	body, err := io.ReadAll(io.LimitReader(resp.Body, maxSitesResponseBytes+1))
	if err != nil {
		return nil, fmt.Errorf("读取响应失败: %w", err)
	}
	if len(body) > maxSitesResponseBytes {
		return nil, fmt.Errorf("站点API响应体超过限制（>%d 字节）", maxSitesResponseBytes)
	}

	if !json.Valid(body) {
		return nil, errors.New("解析JSON失败: invalid JSON payload")
	}

	return json.RawMessage(body), nil
}

// sanitizeURLError 去除 *url.Error 中的完整 URL，防止 IYUU_SIGN 泄漏到日志或错误信息。
func sanitizeURLError(err error) error {
	var urlErr *url.Error
	if errors.As(err, &urlErr) {
		return fmt.Errorf("%s 请求失败: %w", urlErr.Op, urlErr.Err)
	}
	return err
}

func buildSitesAPIURL(sign string) string {
	params := url.Values{}
	params.Set("service", "App.Api.Sites")
	params.Set("sign", sign)
	params.Set("version", "2.0.0")
	return sitesBaseURL + "?" + params.Encode()
}

// RegisterRoutes 注册路由
func (h *Handler) RegisterRoutes(app *fiber.App) {
	app.Get("/top1000.json", h.GetTop1000Data)
	app.Get("/sites.json", h.GetSitesData)
}

// WarmupTop1000 预热 Top1000 内存缓存与 SQLite 数据（与并发 HTTP 请求共享 singleflight）。
func (h *Handler) WarmupTop1000(ctx context.Context) error {
	_, err := h.flights.Do(ctx, h.bgContext(), defaultRefreshTimeout, flightKeyTop1000, h.loadOrRefreshTop1000)
	return err
}

// GetTop1000Data 提供 Top1000 数据接口。
func (h *Handler) GetTop1000Data(c *fiber.Ctx) error {
	now := h.currentTime()
	if snap := h.top1000Cache.Load(); snap.isValid(now) {
		return writeCachedResponse(c, snap, top1000CacheControl)
	}

	waitCtx, cancel := context.WithTimeout(requestUserContext(c), defaultAPITimeout)
	defer cancel()

	snap, err := h.flights.Do(waitCtx, h.bgContext(), defaultRefreshTimeout, flightKeyTop1000, h.loadOrRefreshTop1000)
	if err != nil {
		log.Printf("[%s] 加载数据失败: %v", dataUpdateLogPrefix, err)
		return c.Status(fiber.StatusInternalServerError).JSON(fiber.Map{
			"error": "无法加载数据",
		})
	}

	return writeCachedResponse(c, snap, top1000CacheControl)
}

func (h *Handler) loadOrRefreshTop1000(ctx context.Context) (*cachedResponse, error) {
	now := h.currentTime()
	prev := h.top1000Cache.Load()
	if prev.isValid(now) {
		return prev, nil
	}

	// 支持 rawDataLoader（如 SQLiteStore）时，仅一次读取即可同时判定存在性、过期与复用原始 JSON 字节。
	if loader, ok := h.store.(rawDataLoader); ok {
		return h.loadOrRefreshTop1000Raw(ctx, loader, prev, now)
	}

	if h.shouldUpdateData(ctx) {
		snap, err := h.refreshDataWithSnapshot(ctx)
		if err == nil && snap != nil {
			return snap, nil
		}
		if err != nil {
			log.Printf("[%s] 刷新数据失败: %v", dataUpdateLogPrefix, err)
		}
		return h.fallbackTop1000Snapshot(ctx, prev, true)
	}

	return h.fallbackTop1000Snapshot(ctx, prev, false)
}

func (h *Handler) loadOrRefreshTop1000Raw(
	ctx context.Context,
	loader rawDataLoader,
	prev *cachedResponse,
	now time.Time,
) (*cachedResponse, error) {
	raw, rawErr := loader.LoadDataRaw(ctx)
	var dataTime string
	var metaErr error
	if rawErr == nil {
		dataTime, metaErr = extractTop1000Time(raw)
	}

	if rawErr == nil && metaErr == nil && !h.isTop1000Expired(dataTime, now) {
		return h.cacheTop1000Raw(raw, dataTime, prev, false), nil
	}

	snap, err := h.refreshDataWithSnapshot(ctx)
	if err == nil && snap != nil {
		return snap, nil
	}
	if err != nil {
		log.Printf("[%s] 刷新数据失败: %v", dataUpdateLogPrefix, err)
	}

	if rawErr == nil && metaErr == nil {
		return h.cacheTop1000Raw(raw, dataTime, prev, true), nil
	}
	if prev != nil {
		log.Printf("[%s] 读取存储失败，降级返回内存缓存: rawErr=%v metaErr=%v", dataUpdateLogPrefix, rawErr, metaErr)
		fallback := prev.withWindow(now, now.Add(staleFallbackTTL))
		h.top1000Cache.Store(fallback)
		return fallback, nil
	}
	if metaErr != nil {
		return nil, metaErr
	}
	return nil, rawErr
}

func extractTop1000Time(raw json.RawMessage) (string, error) {
	var meta struct {
		Time string `json:"time"`
	}
	if err := json.Unmarshal(raw, &meta); err != nil {
		return "", fmt.Errorf("解析数据时间字段失败: %w", err)
	}
	return meta.Time, nil
}

func (h *Handler) isTop1000Expired(dataTime string, now time.Time) bool {
	if h.now == nil {
		return storage.IsDataTimeExpired(dataTime)
	}
	parsed, err := time.ParseInLocation(dataTimeLayout, dataTime, shanghaiLocation)
	if err != nil {
		return true
	}
	return now.Sub(parsed) > config.DefaultDataExpire
}

func (h *Handler) cacheTop1000Raw(raw []byte, dataTime string, prev *cachedResponse, isStaleFallback bool) *cachedResponse {
	now := h.currentTime()
	validUntil := computeTop1000ValidUntil(dataTime, now, isStaleFallback)

	var snap *cachedResponse
	if prev != nil && prev.dataTime == dataTime && bytes.Equal(prev.payload, raw) {
		snap = prev.withWindow(now, validUntil)
	} else {
		snap = buildCachedResponse(raw, dataTime, [sha256.Size]byte{}, now, validUntil)
	}
	h.top1000Cache.Store(snap)
	return snap
}

func (h *Handler) fallbackTop1000Snapshot(ctx context.Context, prev *cachedResponse, isStaleFallback bool) (*cachedResponse, error) {
	data, err := h.store.LoadData(ctx)
	if err != nil {
		if prev != nil {
			log.Printf("[%s] 读取存储失败，降级返回内存缓存: %v", dataUpdateLogPrefix, err)
			now := h.currentTime()
			fallback := prev.withWindow(now, now.Add(staleFallbackTTL))
			h.top1000Cache.Store(fallback)
			return fallback, nil
		}
		return nil, err
	}

	return h.cacheTop1000Data(data, prev, isStaleFallback)
}

func (h *Handler) cacheTop1000Data(data *model.ProcessedData, prev *cachedResponse, isStaleFallback bool) (*cachedResponse, error) {
	if data == nil {
		return nil, errors.New("数据为空")
	}

	raw, err := json.Marshal(data)
	if err != nil {
		return nil, fmt.Errorf("序列化数据失败: %w", err)
	}

	return h.cacheTop1000Raw(raw, data.Time, prev, isStaleFallback), nil
}

func computeTop1000ValidUntil(dataTime string, now time.Time, isStaleFallback bool) time.Time {
	if isStaleFallback {
		return now.Add(staleFallbackTTL)
	}

	defaultUntil := now.Add(top1000CacheTTL)
	parsed, err := time.ParseInLocation(dataTimeLayout, dataTime, shanghaiLocation)
	if err != nil {
		return now
	}

	expiresAt := parsed.Add(config.DefaultDataExpire)
	if !expiresAt.After(now) {
		return now
	}
	if expiresAt.Before(defaultUntil) {
		return expiresAt
	}
	return defaultUntil
}

// shouldUpdateData 检查数据是否需要更新
func (h *Handler) shouldUpdateData(ctx context.Context) bool {
	exists, err := h.store.DataExists(ctx)
	if err != nil || !exists {
		return true
	}

	isExpired, err := h.store.IsDataExpired(ctx)
	return err != nil || isExpired
}

// refreshData 刷新数据（带容错机制）
// 返回 error 让调用者知道刷新是否成功
func (h *Handler) refreshData(ctx context.Context) error {
	_, err := h.refreshDataWithSnapshot(ctx)
	return err
}

func (h *Handler) refreshDataWithSnapshot(ctx context.Context) (*cachedResponse, error) {
	var snap *cachedResponse
	err := withUpdateGuard(dataUpdateLogPrefix, h.lock.IsUpdating, h.lock.SetUpdating, func() error {
		log.Printf("[%s] 开始爬取新数据...", dataUpdateLogPrefix)
		newData, err := h.crawler.FetchWithContext(ctx)
		if err != nil {
			log.Printf("[%s] 爬取失败，将尝试回退旧数据: %v", dataUpdateLogPrefix, err)
			return err
		}
		if newData == nil {
			return errors.New("爬虫返回空数据")
		}

		if err := h.store.SaveData(ctx, *newData); err != nil {
			log.Printf("[%s] 保存数据失败: %v", dataUpdateLogPrefix, err)
			return err
		}

		log.Printf("[%s] 数据更新成功（%d 条）", dataUpdateLogPrefix, len(newData.Items))
		built, buildErr := h.cacheTop1000Data(newData, h.top1000Cache.Load(), false)
		if buildErr != nil {
			log.Printf("[%s] 构建内存缓存失败: %v", dataUpdateLogPrefix, buildErr)
			return nil
		}
		snap = built
		return nil
	})
	return snap, err
}

// GetSitesData 提供 IYUU 站点数据接口。
func (h *Handler) GetSitesData(c *fiber.Ctx) error {
	cfg := h.getConfig()
	if cfg.IYYUSign == "" {
		return c.Status(fiber.StatusBadGateway).JSON(fiber.Map{
			"error": "未配置IYUU_SIGN环境变量",
		})
	}

	sign := cfg.IYYUSign
	signDigest := sha256.Sum256([]byte(sign))
	now := h.currentTime()
	if snap := h.sitesCache.Load(); snap.isValid(now) && snap.signDigest == signDigest {
		return writeCachedResponse(c, snap, sitesCacheControl)
	}

	waitCtx, cancel := context.WithTimeout(requestUserContext(c), defaultAPITimeout)
	defer cancel()

	flightKey := flightKeySites + ":" + hex.EncodeToString(signDigest[:8])
	snap, err := h.flights.Do(waitCtx, h.bgContext(), defaultAPITimeout, flightKey, func(ctx context.Context) (*cachedResponse, error) {
		return h.loadOrRefreshSites(ctx, sign, signDigest)
	})
	if err != nil {
		log.Printf("[%s] 加载站点数据失败: %v", sitesUpdateLogPrefix, err)
		return c.Status(fiber.StatusInternalServerError).JSON(fiber.Map{
			"error": "无法加载站点数据",
		})
	}

	return writeCachedResponse(c, snap, sitesCacheControl)
}

func (h *Handler) loadOrRefreshSites(ctx context.Context, sign string, signDigest [sha256.Size]byte) (*cachedResponse, error) {
	now := h.currentTime()
	prev := h.sitesCache.Load()
	if prev.isValid(now) && prev.signDigest == signDigest {
		return prev, nil
	}

	if h.shouldUpdateSitesData(ctx) {
		snap, err := h.refreshSitesDataWithSnapshot(ctx, sign, signDigest)
		if err == nil && snap != nil {
			return snap, nil
		}
		if err != nil {
			log.Printf("[%s] 刷新站点数据失败: %v", sitesUpdateLogPrefix, err)
		}
		return h.fallbackSitesSnapshot(ctx, prev, signDigest, true)
	}

	return h.fallbackSitesSnapshot(ctx, prev, signDigest, false)
}

func (h *Handler) fallbackSitesSnapshot(
	ctx context.Context,
	prev *cachedResponse,
	signDigest [sha256.Size]byte,
	isStaleFallback bool,
) (*cachedResponse, error) {
	data, err := h.sitesStore.LoadSitesData(ctx)
	if err != nil {
		if prev != nil && prev.signDigest == signDigest {
			log.Printf("[%s] 读取站点存储失败，降级返回内存缓存: %v", sitesUpdateLogPrefix, err)
			now := h.currentTime()
			fallback := prev.withWindow(now, now.Add(staleFallbackTTL))
			h.sitesCache.Store(fallback)
			return fallback, nil
		}
		return nil, err
	}

	return h.cacheSitesData(data, prev, signDigest, isStaleFallback), nil
}

func (h *Handler) cacheSitesData(
	data json.RawMessage,
	prev *cachedResponse,
	signDigest [sha256.Size]byte,
	isStaleFallback bool,
) *cachedResponse {
	now := h.currentTime()
	ttl := sitesCacheTTL
	if isStaleFallback {
		ttl = staleFallbackTTL
	}
	validUntil := now.Add(ttl)

	var snap *cachedResponse
	if prev != nil && prev.signDigest == signDigest && bytes.Equal(prev.payload, data) {
		snap = prev.withWindow(now, validUntil)
	} else {
		snap = buildCachedResponse(data, "", signDigest, now, validUntil)
	}
	h.sitesCache.Store(snap)
	return snap
}

// shouldUpdateSitesData 检查站点数据是否需要更新
func (h *Handler) shouldUpdateSitesData(ctx context.Context) bool {
	exists, err := h.sitesStore.SitesDataExists(ctx)
	return err != nil || !exists
}

// refreshSitesData 刷新站点数据（带容错机制）
// 返回 error 让调用者知道刷新是否成功
func (h *Handler) refreshSitesData(ctx context.Context, sign string) error {
	_, err := h.refreshSitesDataWithSnapshot(ctx, sign, sha256.Sum256([]byte(sign)))
	return err
}

func (h *Handler) refreshSitesDataWithSnapshot(
	ctx context.Context,
	sign string,
	signDigest [sha256.Size]byte,
) (*cachedResponse, error) {
	var snap *cachedResponse
	err := withUpdateGuard(sitesUpdateLogPrefix, h.lock.IsSitesUpdating, h.lock.SetSitesUpdating, func() error {
		log.Printf("[%s] 开始获取站点数据...", sitesUpdateLogPrefix)

		result, err := h.sites.FetchSitesData(ctx, sign)
		if err != nil {
			log.Printf("[%s] 获取站点数据失败: %v", sitesUpdateLogPrefix, err)
			return err
		}

		// 保存到存储（24小时TTL）
		if err := h.sitesStore.SaveSitesData(ctx, result); err != nil {
			log.Printf("[%s] 保存数据失败: %v", sitesUpdateLogPrefix, err)
			return fmt.Errorf("保存数据失败: %w", err)
		}

		log.Printf("[%s] 站点数据更新成功", sitesUpdateLogPrefix)
		snap = h.cacheSitesData(result, h.sitesCache.Load(), signDigest, false)
		return nil
	})
	return snap, err
}

func writeCachedResponse(c *fiber.Ctx, snap *cachedResponse, cacheControl string) error {
	c.Set(fiber.HeaderCacheControl, cacheControl)
	c.Set(fiber.HeaderETag, snap.etag)
	if len(snap.gzipPayload) > 0 {
		c.Append(fiber.HeaderVary, fiber.HeaderAcceptEncoding)
	}

	if etagMatches(c.Get(fiber.HeaderIfNoneMatch), snap.etag) {
		return c.SendStatus(fiber.StatusNotModified)
	}

	c.Set(fiber.HeaderContentType, contentTypeJSONUTF8)
	if len(snap.gzipPayload) > 0 && acceptsGzip(c.Get(fiber.HeaderAcceptEncoding)) {
		c.Set(fiber.HeaderContentEncoding, "gzip")
		return c.Send(snap.gzipPayload)
	}

	return c.Send(snap.payload)
}

func requestUserContext(c *fiber.Ctx) context.Context {
	if ctx := c.UserContext(); ctx != nil {
		return ctx
	}
	return context.Background()
}

func withUpdateGuard(logPrefix string, isUpdating func() bool, setUpdating func(bool), fn func() error) error {
	if isUpdating() {
		log.Printf("[%s] 正在更新中，跳过", logPrefix)
		return nil
	}

	setUpdating(true)
	defer setUpdating(false)

	return fn()
}
