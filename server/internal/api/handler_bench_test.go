package api

import (
	"fmt"
	"io"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/gofiber/fiber/v2"
	"github.com/gofiber/fiber/v2/middleware/compress"
	"top1000/internal/config"
	"top1000/internal/model"
)

func buildBenchmarkProcessedData(count int) *model.ProcessedData {
	items := make([]model.SiteItem, count)
	for i := range count {
		items[i] = model.SiteItem{
			ID:          i + 1,
			SiteName:    fmt.Sprintf("示例站点-%03d", i%100),
			SiteID:      fmt.Sprintf("%d", 100000+i),
			Duplication: fmt.Sprintf("%.2f%%", float64(i%100)*0.75),
			Size:        fmt.Sprintf("%.2f GB", float64(i%500)+1.25),
		}
	}
	return &model.ProcessedData{
		Time:  time.Now().Format("2006-01-02 15:04:05"),
		Items: items,
	}
}

func buildBenchmarkSitesJSON(count int) []byte {
	var b strings.Builder
	b.WriteString(`{"ret":200,"data":{"sites":[`)
	for i := range count {
		if i > 0 {
			b.WriteByte(',')
		}
		fmt.Fprintf(&b, `{"id":%d,"site":"site%d","nickname":"站点%d","base_url":"site%d.example.com","download_page":"download.php?id={}","details_page":"details.php?id={}","is_https":1,"cookie_required":1}`,
			i+1, i, i, i)
	}
	b.WriteString(`]}}`)
	return []byte(b.String())
}

func newBenchmarkApp(h *Handler) *fiber.App {
	app := fiber.New(fiber.Config{DisableStartupMessage: true})
	app.Use(compress.New())
	h.RegisterRoutes(app)
	return app
}

func newBenchmarkHandler() *Handler {
	store := &stubDataStore{
		data:       buildBenchmarkProcessedData(1000),
		dataExists: true,
		expired:    false,
	}
	sitesStore := &stubSitesStore{
		data:   buildBenchmarkSitesJSON(120),
		exists: true,
	}
	return newTestHandler(
		store,
		sitesStore,
		&stubUpdateLock{},
		&stubCrawler{},
		&stubSitesFetcher{},
		&config.Config{IYYUSign: "bench-sign"},
	)
}

func runBenchmarkRequest(b *testing.B, app *fiber.App, path string, headers map[string]string) {
	b.Helper()
	b.ReportAllocs()
	b.ResetTimer()

	for b.Loop() {
		req := httptest.NewRequest("GET", path, nil)
		for k, v := range headers {
			req.Header.Set(k, v)
		}
		resp, err := app.Test(req, -1)
		if err != nil {
			b.Fatalf("app.Test 失败: %v", err)
		}
		_, _ = io.Copy(io.Discard, resp.Body)
		_ = resp.Body.Close()
	}
}

func BenchmarkGetTop1000Data(b *testing.B) {
	app := newBenchmarkApp(newBenchmarkHandler())
	// 预热一次
	resp, err := app.Test(httptest.NewRequest("GET", "/top1000.json", nil), -1)
	if err != nil {
		b.Fatal(err)
	}
	_, _ = io.Copy(io.Discard, resp.Body)
	_ = resp.Body.Close()

	runBenchmarkRequest(b, app, "/top1000.json", nil)
}

func BenchmarkGetTop1000DataGzip(b *testing.B) {
	app := newBenchmarkApp(newBenchmarkHandler())
	// 预热一次
	req := httptest.NewRequest("GET", "/top1000.json", nil)
	req.Header.Set("Accept-Encoding", "gzip")
	resp, err := app.Test(req, -1)
	if err != nil {
		b.Fatal(err)
	}
	_, _ = io.Copy(io.Discard, resp.Body)
	_ = resp.Body.Close()

	runBenchmarkRequest(b, app, "/top1000.json", map[string]string{
		"Accept-Encoding": "gzip",
	})
}

func BenchmarkGetTop1000DataNotModified(b *testing.B) {
	app := newBenchmarkApp(newBenchmarkHandler())
	req := httptest.NewRequest("GET", "/top1000.json", nil)
	req.Header.Set("Accept-Encoding", "gzip")
	resp, err := app.Test(req, -1)
	if err != nil {
		b.Fatal(err)
	}
	etag := resp.Header.Get("ETag")
	_, _ = io.Copy(io.Discard, resp.Body)
	_ = resp.Body.Close()

	headers := map[string]string{"Accept-Encoding": "gzip"}
	if etag != "" {
		headers["If-None-Match"] = etag
	}
	runBenchmarkRequest(b, app, "/top1000.json", headers)
}

func BenchmarkGetSitesData(b *testing.B) {
	app := newBenchmarkApp(newBenchmarkHandler())
	resp, err := app.Test(httptest.NewRequest("GET", "/sites.json", nil), -1)
	if err != nil {
		b.Fatal(err)
	}
	_, _ = io.Copy(io.Discard, resp.Body)
	_ = resp.Body.Close()

	runBenchmarkRequest(b, app, "/sites.json", nil)
}

func BenchmarkGetSitesDataGzip(b *testing.B) {
	app := newBenchmarkApp(newBenchmarkHandler())
	req := httptest.NewRequest("GET", "/sites.json", nil)
	req.Header.Set("Accept-Encoding", "gzip")
	resp, err := app.Test(req, -1)
	if err != nil {
		b.Fatal(err)
	}
	_, _ = io.Copy(io.Discard, resp.Body)
	_ = resp.Body.Close()

	runBenchmarkRequest(b, app, "/sites.json", map[string]string{
		"Accept-Encoding": "gzip",
	})
}
