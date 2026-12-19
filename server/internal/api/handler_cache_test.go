package api

import (
	"bytes"
	"compress/gzip"
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"runtime"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/gofiber/fiber/v2"
	"github.com/gofiber/fiber/v2/middleware/compress"
	"top1000/internal/config"
	"top1000/internal/model"
)

func TestCacheHelpers(t *testing.T) {
	t.Run("etagMatches", func(t *testing.T) {
		target := `W/"abc123"`
		cases := []struct {
			name        string
			ifNoneMatch string
			want        bool
		}{
			{"empty", "", false},
			{"exact weak", `W/"abc123"`, true},
			{"strong matches weak", `"abc123"`, true},
			{"list contains match", `"other", W/"abc123", "third"`, true},
			{"wildcard", "*", true},
			{"mismatch", `W/"different"`, false},
			{"lowercase w ignored", `w/"abc123"`, false},
		}
		for _, tc := range cases {
			t.Run(tc.name, func(t *testing.T) {
				if got := etagMatches(tc.ifNoneMatch, target); got != tc.want {
					t.Fatalf("etagMatches(%q, %q) = %v, want %v", tc.ifNoneMatch, target, got, tc.want)
				}
			})
		}
	})

	t.Run("acceptsGzip", func(t *testing.T) {
		cases := []struct {
			header string
			want   bool
		}{
			{"", false},
			{"gzip", true},
			{"br, gzip, deflate", true},
			{"GZIP;q=0.8", true},
			{"x-gzip", true},
			{"gzip;q=0", false},
			{"gzip;q=0.0, *;q=1", false},
			{"*;q=1", true},
			{"*;q=0", false},
			{"br", false},
			{"xgzip", false},
			{"gzip;q=invalid", false},
			{"gzip;q=1.5", false},
		}
		for _, tc := range cases {
			if got := acceptsGzip(tc.header); got != tc.want {
				t.Fatalf("acceptsGzip(%q) = %v, want %v", tc.header, got, tc.want)
			}
		}
	})

	t.Run("buildCachedResponseCopiesPayload", func(t *testing.T) {
		raw := []byte(`{"k":"v"}`)
		snap := buildCachedResponse(raw, "2026-01-01 00:00:00", [sha256.Size]byte{}, time.Now(), time.Now().Add(time.Minute))
		raw[2] = 'X'
		if string(snap.payload) != `{"k":"v"}` {
			t.Fatalf("快照字节被外部修改污染: %s", snap.payload)
		}
		if snap.gzipPayload != nil {
			t.Fatalf("小于阈值(%d)的响应不应预压缩", minPrecompressBytes)
		}
		if !strings.HasPrefix(snap.etag, `W/"`) || !strings.HasSuffix(snap.etag, `"`) {
			t.Fatalf("ETag 格式不符合弱 ETag 规范: %s", snap.etag)
		}
	})
}

func TestETagAnd304ConditionalRequest(t *testing.T) {
	now := time.Now()
	largeData := buildBenchmarkProcessedData(50)
	largeSites := buildBenchmarkSitesJSON(40)
	h := newTestHandler(
		&stubDataStore{data: largeData, dataExists: true, expired: false},
		&stubSitesStore{data: largeSites, exists: true},
		&stubUpdateLock{},
		&stubCrawler{},
		&stubSitesFetcher{},
		&config.Config{IYYUSign: "test-sign"},
	)
	h.now = func() time.Time { return now }

	app := fiber.New(fiber.Config{DisableStartupMessage: true})
	app.Use(compress.New())
	h.RegisterRoutes(app)

	for _, tc := range []struct {
		path      string
		wantCache string
	}{
		{"/top1000.json", top1000CacheControl},
		{"/sites.json", sitesCacheControl},
	} {
		t.Run(tc.path, func(t *testing.T) {
			req1 := httptest.NewRequest("GET", tc.path, nil)
			req1.Header.Set("Accept-Encoding", "gzip")
			resp1, err := app.Test(req1)
			if err != nil {
				t.Fatalf("请求失败: %v", err)
			}
			defer resp1.Body.Close()

			if resp1.StatusCode != fiber.StatusOK {
				t.Fatalf("状态码 = %d, want 200", resp1.StatusCode)
			}
			etag := resp1.Header.Get("ETag")
			if etag == "" {
				t.Fatal("缺少 ETag 响应头")
			}
			if got := resp1.Header.Get("Cache-Control"); got != tc.wantCache {
				t.Fatalf("Cache-Control = %q, want %q", got, tc.wantCache)
			}
			if got := resp1.Header.Get("Content-Encoding"); got != "gzip" {
				t.Fatalf("Content-Encoding = %q, want gzip", got)
			}
			if !strings.Contains(resp1.Header.Get("Vary"), "Accept-Encoding") {
				t.Fatalf("Vary 缺少 Accept-Encoding: %q", resp1.Header.Get("Vary"))
			}

			// 验证 gzip 解压一次即可还原为合法 JSON（未被双重压缩）。
			gzBytes, err := io.ReadAll(resp1.Body)
			if err != nil {
				t.Fatalf("读取压缩体失败: %v", err)
			}
			gr, err := gzip.NewReader(bytes.NewReader(gzBytes))
			if err != nil {
				t.Fatalf("响应体不是有效 gzip: %v", err)
			}
			plainBytes, err := io.ReadAll(gr)
			_ = gr.Close()
			if err != nil {
				t.Fatalf("解压失败: %v", err)
			}
			if !json.Valid(plainBytes) {
				t.Fatal("解压后不是合法 JSON")
			}

			// 带 If-None-Match 命中返回 304 空体。
			req2 := httptest.NewRequest("GET", tc.path, nil)
			req2.Header.Set("Accept-Encoding", "gzip")
			req2.Header.Set("If-None-Match", etag)
			resp2, err := app.Test(req2)
			if err != nil {
				t.Fatalf("条件请求失败: %v", err)
			}
			defer resp2.Body.Close()

			if resp2.StatusCode != fiber.StatusNotModified {
				t.Fatalf("状态码 = %d, want 304", resp2.StatusCode)
			}
			body2, _ := io.ReadAll(resp2.Body)
			if len(body2) != 0 {
				t.Fatalf("304 响应不应包含 body，得到 %d 字节", len(body2))
			}
			if resp2.Header.Get("ETag") != etag {
				t.Fatalf("304 ETag = %q, want %q", resp2.Header.Get("ETag"), etag)
			}
			if resp2.Header.Get("Cache-Control") != tc.wantCache {
				t.Fatalf("304 Cache-Control = %q, want %q", resp2.Header.Get("Cache-Control"), tc.wantCache)
			}
			if resp2.Header.Get("Content-Encoding") != "" {
				t.Fatalf("304 不应设置 Content-Encoding: %q", resp2.Header.Get("Content-Encoding"))
			}

			// 客户端显式拒绝 gzip 时返回未压缩 JSON。
			req3 := httptest.NewRequest("GET", tc.path, nil)
			req3.Header.Set("Accept-Encoding", "gzip;q=0")
			resp3, err := app.Test(req3)
			if err != nil {
				t.Fatalf("identity 请求失败: %v", err)
			}
			defer resp3.Body.Close()

			if resp3.Header.Get("Content-Encoding") != "" {
				t.Fatalf("gzip;q=0 时不应返回压缩响应: %q", resp3.Header.Get("Content-Encoding"))
			}
			body3, _ := io.ReadAll(resp3.Body)
			if !json.Valid(body3) {
				t.Fatal("identity 响应不是合法 JSON")
			}
		})
	}
}

func TestMemoryCacheHitAndExpiryRefresh(t *testing.T) {
	current := time.Date(2026, 6, 1, 12, 0, 0, 0, shanghaiLocation)
	initial := &model.ProcessedData{
		Time:  current.Format(dataTimeLayout),
		Items: []model.SiteItem{{ID: 1, SiteName: "初始站点", SiteID: "100"}},
	}
	fresh := &model.ProcessedData{
		Time:  current.Add(2 * time.Minute).Format(dataTimeLayout),
		Items: []model.SiteItem{{ID: 1, SiteName: "更新站点", SiteID: "200"}},
	}
	store := &countingDataStore{
		data:       initial,
		dataExists: true,
		expired:    false,
	}
	crawler := &syncCrawler{data: fresh}
	h := newHandler(store, &stubSitesStore{}, &stubUpdateLock{}, crawler, &stubSitesFetcher{}, func() *config.Config { return &config.Config{} })
	h.now = func() time.Time { return current }

	app := fiber.New(fiber.Config{DisableStartupMessage: true})
	h.RegisterRoutes(app)

	// 首次请求：冷启动回源 store。
	resp1, err := app.Test(httptest.NewRequest("GET", "/top1000.json", nil))
	if err != nil || resp1.StatusCode != fiber.StatusOK {
		t.Fatalf("首次请求失败: status=%d err=%v", resp1.StatusCode, err)
	}
	etag1 := resp1.Header.Get("ETag")
	_ = resp1.Body.Close()
	if got := store.loadCalls.Load(); got != 1 {
		t.Fatalf("首次加载 LoadData 次数 = %d, want 1", got)
	}

	// TTL 内再次请求：直接命中内存缓存，不访问 store。
	current = current.Add(30 * time.Second)
	resp2, err := app.Test(httptest.NewRequest("GET", "/top1000.json", nil))
	if err != nil || resp2.StatusCode != fiber.StatusOK {
		t.Fatalf("缓存请求失败: status=%d err=%v", resp2.StatusCode, err)
	}
	_ = resp2.Body.Close()
	if got := store.loadCalls.Load(); got != 1 {
		t.Fatalf("TTL 内命中缓存不应再次调用 LoadData，实际=%d", got)
	}

	// 超过本地 TTL 但数据未变：重新校验 store，ETag 保持不变。
	current = current.Add(time.Minute)
	resp3, err := app.Test(httptest.NewRequest("GET", "/top1000.json", nil))
	if err != nil || resp3.StatusCode != fiber.StatusOK {
		t.Fatalf("复核请求失败: status=%d err=%v", resp3.StatusCode, err)
	}
	etag3 := resp3.Header.Get("ETag")
	_ = resp3.Body.Close()
	if store.loadCalls.Load() != 2 {
		t.Fatalf("超过本地 TTL 应重新调用 LoadData，实际=%d", store.loadCalls.Load())
	}
	if etag3 != etag1 {
		t.Fatalf("内容未变时 ETag 应保持不变: %q != %q", etag3, etag1)
	}

	// 标记过期并推进时钟：应触发爬取并直接更新缓存（不再额外 LoadData）。
	store.mu.Lock()
	store.expired = true
	store.mu.Unlock()
	current = current.Add(2 * time.Minute)
	resp4, err := app.Test(httptest.NewRequest("GET", "/top1000.json", nil))
	if err != nil || resp4.StatusCode != fiber.StatusOK {
		t.Fatalf("刷新请求失败: status=%d err=%v", resp4.StatusCode, err)
	}
	var got model.ProcessedData
	decodeResponse(t, resp4, &got)
	_ = resp4.Body.Close()
	if got.Items[0].SiteName != "更新站点" {
		t.Fatalf("期望返回更新站点，得到 %+v", got.Items)
	}
	if crawler.calls.Load() != 1 {
		t.Fatalf("crawler 调用次数 = %d, want 1", crawler.calls.Load())
	}
	if store.loadCalls.Load() != 2 {
		t.Fatalf("刷新成功应直接写入内存快照而不额外 LoadData，实际=%d", store.loadCalls.Load())
	}
	if resp4.Header.Get("ETag") == etag1 {
		t.Fatal("数据更新后 ETag 应变化")
	}
}

func TestFallbackToMemoryCacheWhenStoreFails(t *testing.T) {
	current := time.Date(2026, 6, 1, 12, 0, 0, 0, shanghaiLocation)
	store := &countingDataStore{
		data: &model.ProcessedData{
			Time:  current.Format(dataTimeLayout),
			Items: []model.SiteItem{{ID: 1, SiteName: "内存兜底", SiteID: "1"}},
		},
		dataExists: true,
	}
	h := newHandler(store, &stubSitesStore{}, &stubUpdateLock{}, &syncCrawler{err: errors.New("upstream down")}, &stubSitesFetcher{}, func() *config.Config { return &config.Config{} })
	h.now = func() time.Time { return current }

	app := fiber.New(fiber.Config{DisableStartupMessage: true})
	h.RegisterRoutes(app)

	resp1, err := app.Test(httptest.NewRequest("GET", "/top1000.json", nil))
	if err != nil || resp1.StatusCode != fiber.StatusOK {
		t.Fatalf("首次请求失败: status=%d err=%v", resp1.StatusCode, err)
	}
	_ = resp1.Body.Close()

	// 模拟 Redis 故障且本地 TTL 已过：应降级返回旧内存快照。
	store.mu.Lock()
	store.loadErr = errors.New("redis down")
	store.existsErr = errors.New("redis down")
	store.mu.Unlock()
	current = current.Add(2 * time.Minute)

	resp2, err := app.Test(httptest.NewRequest("GET", "/top1000.json", nil))
	if err != nil || resp2.StatusCode != fiber.StatusOK {
		t.Fatalf("降级请求应返回 200: status=%d err=%v", resp2.StatusCode, err)
	}
	var got model.ProcessedData
	decodeResponse(t, resp2, &got)
	_ = resp2.Body.Close()
	if got.Items[0].SiteName != "内存兜底" {
		t.Fatalf("期望返回内存兜底数据，得到 %+v", got.Items)
	}
}

func TestConcurrentRequestsSingleflight(t *testing.T) {
	now := time.Now()
	freshTop := &model.ProcessedData{
		Time:  now.Format(dataTimeLayout),
		Items: []model.SiteItem{{ID: 1, SiteName: "并发站点", SiteID: "777"}},
	}
	store := &countingDataStore{}
	crawler := &syncCrawler{data: freshTop, delay: 40 * time.Millisecond}
	sitesStore := &syncSitesStore{}
	sitesFetcher := &syncSitesFetcher{
		data:  json.RawMessage(`{"data":{"sites":[{"site":"demo"}]}}`),
		delay: 40 * time.Millisecond,
	}
	lock := &syncUpdateLock{}
	h := newHandler(store, sitesStore, lock, crawler, sitesFetcher, func() *config.Config { return &config.Config{IYYUSign: "sign"} })
	h.now = func() time.Time { return now }

	app := fiber.New(fiber.Config{DisableStartupMessage: true})
	h.RegisterRoutes(app)

	const concurrency = 20
	var wg sync.WaitGroup
	errs := make(chan error, concurrency*2)

	for range concurrency {
		wg.Add(2)
		go func() {
			defer wg.Done()
			resp, err := app.Test(httptest.NewRequest("GET", "/top1000.json", nil), 5000)
			if err != nil {
				errs <- err
				return
			}
			defer resp.Body.Close()
			if resp.StatusCode != fiber.StatusOK {
				errs <- errors.New("top1000 non-200")
			}
		}()
		go func() {
			defer wg.Done()
			resp, err := app.Test(httptest.NewRequest("GET", "/sites.json", nil), 5000)
			if err != nil {
				errs <- err
				return
			}
			defer resp.Body.Close()
			if resp.StatusCode != fiber.StatusOK {
				errs <- errors.New("sites non-200")
			}
		}()
	}
	wg.Wait()
	close(errs)

	for err := range errs {
		t.Fatalf("并发请求失败: %v", err)
	}
	if got := crawler.calls.Load(); got != 1 {
		t.Fatalf("crawler 应只被调用 1 次，实际=%d", got)
	}
	if got := sitesFetcher.calls.Load(); got != 1 {
		t.Fatalf("sitesFetcher 应只被调用 1 次，实际=%d", got)
	}
}

func TestSingleflightCallerCancelAndPanicRecovery(t *testing.T) {
	var g singleflightGroup[string]
	started := make(chan struct{})
	release := make(chan struct{})

	cancelCtx, cancel := context.WithCancel(context.Background())
	errCh1 := make(chan error, 1)
	go func() {
		_, err := g.Do(cancelCtx, context.Background(), time.Second, "k", func(ctx context.Context) (string, error) {
			close(started)
			<-release
			if ctx.Err() != nil {
				return "", ctx.Err()
			}
			return "ok", nil
		})
		errCh1 <- err
	}()

	<-started
	resCh2 := make(chan string, 1)
	errCh2 := make(chan error, 1)
	go func() {
		val, err := g.Do(context.Background(), context.Background(), time.Second, "k", func(ctx context.Context) (string, error) {
			return "should-not-run", nil
		})
		resCh2 <- val
		errCh2 <- err
	}()

	// 确定性等待第二个调用方进入 g.Do 并挂载到同一 flightCall，消除测试竞态。
	deadline := time.Now().Add(time.Second)
	for {
		g.mu.Lock()
		call := g.calls["k"]
		waiters := 0
		if call != nil {
			waiters = call.waiters
		}
		g.mu.Unlock()
		if waiters == 2 {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("等待第二个调用方加入 singleflight 超时")
		}
		runtime.Gosched()
	}

	// 取消首个调用方后，leader 仍应继续完成并将结果交给第二个调用方。
	cancel()
	if err := <-errCh1; !errors.Is(err, context.Canceled) {
		t.Fatalf("取消方应返回 context.Canceled，得到 %v", err)
	}
	close(release)
	if err := <-errCh2; err != nil {
		t.Fatalf("第二个调用方意外失败: %v", err)
	}
	if val := <-resCh2; val != "ok" {
		t.Fatalf("第二个调用方得到 %q, want ok", val)
	}

	// panic 应被恢复并转为错误，后续调用可恢复正常。
	_, err := g.Do(context.Background(), context.Background(), time.Second, "panic-key", func(context.Context) (string, error) {
		panic("boom")
	})
	if err == nil || !strings.Contains(err.Error(), "panic") {
		t.Fatalf("期望返回包含 panic 的错误，得到 %v", err)
	}
	val, err := g.Do(context.Background(), context.Background(), time.Second, "panic-key", func(context.Context) (string, error) {
		return "recovered", nil
	})
	if err != nil || val != "recovered" {
		t.Fatalf("panic 后应可恢复: val=%q err=%v", val, err)
	}
}

func TestWarmupTop1000PopulatesCache(t *testing.T) {
	now := time.Now()
	store := &countingDataStore{
		data: &model.ProcessedData{
			Time:  now.Format(dataTimeLayout),
			Items: []model.SiteItem{{ID: 1, SiteName: "预热站点", SiteID: "42"}},
		},
		dataExists: true,
	}
	h := newHandler(store, &stubSitesStore{}, &syncUpdateLock{}, &syncCrawler{}, &syncSitesFetcher{}, func() *config.Config { return &config.Config{} })
	h.now = func() time.Time { return now }

	if err := h.WarmupTop1000(context.Background()); err != nil {
		t.Fatalf("WarmupTop1000 失败: %v", err)
	}
	if store.loadCalls.Load() != 1 {
		t.Fatalf("预热应调用 1 次 LoadData，实际=%d", store.loadCalls.Load())
	}

	app := fiber.New(fiber.Config{DisableStartupMessage: true})
	h.RegisterRoutes(app)
	resp, err := app.Test(httptest.NewRequest("GET", "/top1000.json", nil))
	if err != nil || resp.StatusCode != fiber.StatusOK {
		t.Fatalf("预热后请求失败: status=%d err=%v", resp.StatusCode, err)
	}
	_ = resp.Body.Close()
	if store.loadCalls.Load() != 1 {
		t.Fatalf("预热后请求应命中内存缓存，实际 LoadData=%d", store.loadCalls.Load())
	}
}

func TestSanitizeURLErrorDoesNotLeakSign(t *testing.T) {
	rawErr := &url.Error{
		Op:  "Get",
		URL: "https://api.iyuu.cn/index.php?service=App.Api.Sites&sign=SUPER_SECRET_SIGN&version=2.0.0",
		Err: errors.New("dial tcp timeout"),
	}
	sanitized := sanitizeURLError(rawErr)
	if strings.Contains(sanitized.Error(), "SUPER_SECRET_SIGN") {
		t.Fatalf("脱敏失败，错误包含 sign: %v", sanitized)
	}
	if !strings.Contains(sanitized.Error(), "dial tcp timeout") {
		t.Fatalf("脱敏丢失底层错误: %v", sanitized)
	}
}

func TestSitesFetcherClientReuseAndValidation(t *testing.T) {
	f := &defaultSitesFetcher{
		getConfig: func() *config.Config { return &config.Config{} },
	}
	c1 := f.httpClient(context.Background(), false)
	c2 := f.httpClient(context.Background(), false)
	c3 := f.httpClient(context.Background(), true)
	if c1.Transport == nil || c1.Transport != c2.Transport {
		t.Fatal("相同 TLS 配置应复用同一 Transport")
	}
	if c1.Transport == c3.Transport {
		t.Fatal("不同 TLS 配置应使用独立 Transport")
	}

	// 验证复用 Transport 的客户端可正常完成请求。
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte(`{"ok":true}`))
	}))
	defer srv.Close()

	resp, err := c1.Get(srv.URL)
	if err != nil {
		t.Fatalf("复用客户端请求失败: %v", err)
	}
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("状态码 = %d, want 200", resp.StatusCode)
	}

	// 验证 buildSitesAPIURL 正确编码参数。
	built := buildSitesAPIURL("a+b&c=1")
	parsed, err := url.Parse(built)
	if err != nil {
		t.Fatalf("buildSitesAPIURL 生成非法 URL: %v", err)
	}
	if parsed.Query().Get("sign") != "a+b&c=1" {
		t.Fatalf("sign 参数编码不正确: %q", parsed.Query().Get("sign"))
	}
}

func TestRawDataLoaderSkipsLoadDataAndHandlesFallback(t *testing.T) {
	current := time.Date(2026, 6, 1, 12, 0, 0, 0, shanghaiLocation)
	rawFresh := json.RawMessage(`{"time":"` + current.Format(dataTimeLayout) + `","items":[{"id":1,"siteName":"原始直读","siteid":"101"}]}`)
	rawStale := json.RawMessage(`{"time":"` + current.Add(-48*time.Hour).Format(dataTimeLayout) + `","items":[{"id":1,"siteName":"旧原始数据","siteid":"102"}]}`)

	store := &fakeRawDataStore{raw: rawFresh}
	crawler := &syncCrawler{err: errors.New("crawler down")}
	h := newHandler(store, &stubSitesStore{}, &syncUpdateLock{}, crawler, &syncSitesFetcher{}, func() *config.Config { return &config.Config{} })
	h.now = func() time.Time { return current }

	app := fiber.New(fiber.Config{DisableStartupMessage: true})
	h.RegisterRoutes(app)

	// 1. 新鲜数据：仅调用 1 次 LoadDataRaw，不触发 LoadData / DataExists / IsDataExpired。
	resp1, err := app.Test(httptest.NewRequest("GET", "/top1000.json", nil))
	if err != nil || resp1.StatusCode != fiber.StatusOK {
		t.Fatalf("直读请求失败: status=%d err=%v", resp1.StatusCode, err)
	}
	var body1 model.ProcessedData
	decodeResponse(t, resp1, &body1)
	_ = resp1.Body.Close()
	if body1.Items[0].SiteName != "原始直读" {
		t.Fatalf("返回数据不正确: %+v", body1.Items)
	}
	if store.rawCalls.Load() != 1 || store.loadCalls.Load() != 0 || store.existsCalls.Load() != 0 || store.expiredCalls.Load() != 0 {
		t.Fatalf("预期仅调用 LoadDataRaw=1，实际 raw=%d load=%d exists=%d expired=%d",
			store.rawCalls.Load(), store.loadCalls.Load(), store.existsCalls.Load(), store.expiredCalls.Load())
	}

	// 2. 过期且刷新失败：直接复用刚读到的 rawStale 兜底返回，不再额外读存储。
	store.mu.Lock()
	store.raw = rawStale
	store.mu.Unlock()
	current = current.Add(2 * time.Minute)
	resp2, err := app.Test(httptest.NewRequest("GET", "/top1000.json", nil))
	if err != nil || resp2.StatusCode != fiber.StatusOK {
		t.Fatalf("过期兜底请求失败: status=%d err=%v", resp2.StatusCode, err)
	}
	var body2 model.ProcessedData
	decodeResponse(t, resp2, &body2)
	_ = resp2.Body.Close()
	if body2.Items[0].SiteName != "旧原始数据" {
		t.Fatalf("预期返回旧原始数据，得到 %+v", body2.Items)
	}
	if store.rawCalls.Load() != 2 || store.loadCalls.Load() != 0 || crawler.calls.Load() != 1 {
		t.Fatalf("预期 raw=2 load=0 crawler=1，实际 raw=%d load=%d crawler=%d",
			store.rawCalls.Load(), store.loadCalls.Load(), crawler.calls.Load())
	}
}

type fakeRawDataStore struct {
	mu           sync.Mutex
	raw          json.RawMessage
	rawErr       error
	rawCalls     atomic.Int64
	loadCalls    atomic.Int64
	existsCalls  atomic.Int64
	expiredCalls atomic.Int64
}

func (s *fakeRawDataStore) LoadDataRaw(context.Context) (json.RawMessage, error) {
	s.rawCalls.Add(1)
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.rawErr != nil {
		return nil, s.rawErr
	}
	return append(json.RawMessage(nil), s.raw...), nil
}

func (s *fakeRawDataStore) LoadData(context.Context) (*model.ProcessedData, error) {
	s.loadCalls.Add(1)
	return nil, errors.New("unexpected LoadData call")
}

func (s *fakeRawDataStore) SaveData(_ context.Context, data model.ProcessedData) error {
	b, err := json.Marshal(data)
	if err != nil {
		return err
	}
	s.mu.Lock()
	s.raw = b
	s.mu.Unlock()
	return nil
}

func (s *fakeRawDataStore) DataExists(context.Context) (bool, error) {
	s.existsCalls.Add(1)
	return true, nil
}

func (s *fakeRawDataStore) IsDataExpired(context.Context) (bool, error) {
	s.expiredCalls.Add(1)
	return false, nil
}

type countingDataStore struct {
	mu         sync.Mutex
	data       *model.ProcessedData
	loadErr    error
	saveErr    error
	dataExists bool
	existsErr  error
	expired    bool
	expiredErr error
	loadCalls  atomic.Int64
	saveCalls  atomic.Int64
}

func (s *countingDataStore) LoadData(context.Context) (*model.ProcessedData, error) {
	s.loadCalls.Add(1)
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.loadErr != nil {
		return nil, s.loadErr
	}
	if s.data == nil {
		return nil, errors.New("no data")
	}
	cloned := *s.data
	return &cloned, nil
}

func (s *countingDataStore) SaveData(_ context.Context, data model.ProcessedData) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.saveErr != nil {
		return s.saveErr
	}
	s.saveCalls.Add(1)
	cloned := data
	s.data = &cloned
	s.dataExists = true
	s.expired = false
	return nil
}

func (s *countingDataStore) DataExists(context.Context) (bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.existsErr != nil {
		return false, s.existsErr
	}
	return s.dataExists, nil
}

func (s *countingDataStore) IsDataExpired(context.Context) (bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.expiredErr != nil {
		return false, s.expiredErr
	}
	return s.expired, nil
}

type syncSitesStore struct {
	mu        sync.Mutex
	data      json.RawMessage
	exists    bool
	saveCalls atomic.Int64
}

func (s *syncSitesStore) LoadSitesData(context.Context) (json.RawMessage, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.data == nil {
		return nil, errors.New("no sites data")
	}
	return append(json.RawMessage(nil), s.data...), nil
}

func (s *syncSitesStore) SaveSitesData(_ context.Context, data json.RawMessage) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.saveCalls.Add(1)
	s.data = append(json.RawMessage(nil), data...)
	s.exists = true
	return nil
}

func (s *syncSitesStore) SitesDataExists(context.Context) (bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.exists, nil
}

type syncUpdateLock struct {
	updating      atomic.Bool
	sitesUpdating atomic.Bool
}

func (s *syncUpdateLock) IsUpdating() bool        { return s.updating.Load() }
func (s *syncUpdateLock) SetUpdating(v bool)      { s.updating.Store(v) }
func (s *syncUpdateLock) IsSitesUpdating() bool   { return s.sitesUpdating.Load() }
func (s *syncUpdateLock) SetSitesUpdating(v bool) { s.sitesUpdating.Store(v) }

type syncCrawler struct {
	data  *model.ProcessedData
	err   error
	delay time.Duration
	calls atomic.Int64
}

func (s *syncCrawler) FetchWithContext(ctx context.Context) (*model.ProcessedData, error) {
	s.calls.Add(1)
	if s.delay > 0 {
		select {
		case <-time.After(s.delay):
		case <-ctx.Done():
			return nil, ctx.Err()
		}
	}
	if s.err != nil {
		return nil, s.err
	}
	return s.data, nil
}

type syncSitesFetcher struct {
	data  json.RawMessage
	err   error
	delay time.Duration
	calls atomic.Int64
}

func (s *syncSitesFetcher) FetchSitesData(ctx context.Context, _ string) (json.RawMessage, error) {
	s.calls.Add(1)
	if s.delay > 0 {
		select {
		case <-time.After(s.delay):
		case <-ctx.Done():
			return nil, ctx.Err()
		}
	}
	if s.err != nil {
		return nil, s.err
	}
	return s.data, nil
}
