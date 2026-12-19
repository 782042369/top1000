package crawler

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"log"
	"net/http"
	"strings"
	"sync"
	"time"
	"top1000/internal/config"
	"top1000/internal/httpclient"
	"top1000/internal/model"
	"top1000/internal/storage"
)

const (
	logPrefix            = "爬虫"
	httpTimeout          = 10 * time.Second
	preloadTimeout       = 22 * time.Second
	maxRetries           = 2
	retryInterval        = 1 * time.Second
	maxRetryBackoff      = 5 * time.Second
	maxResponseBodyBytes = 10 * 1024 * 1024
	maxDrainBytes        = 4 * 1024
	linesPerItem         = 3
	timePrefix           = "create time "
	timeSuffix           = " by "
	fieldSeparator       = "："
	siteNamePrefix       = "站名："
	siteIDPrefix         = " 【ID："
	siteIDSuffix         = "】"
)

var (
	taskMutex sync.Mutex
	// 哨兵错误，用于 errors.Is 检查
	ErrFetchingCancelled = errors.New("爬取被取消")
	ErrTaskRunning       = errors.New("任务正在执行中")
	errBodyTooLarge      = errors.New("响应体超过大小上限")
)

type httpStatusError struct {
	StatusCode int
}

func (e *httpStatusError) Error() string {
	return fmt.Sprintf("API返回错误状态码: %d", e.StatusCode)
}

type tryLocker interface {
	TryLock() bool
	Unlock()
}

// Fetcher 封装 Top1000 抓取依赖，方便测试替换。
type Fetcher struct {
	apiURL        string
	timeout       time.Duration
	maxRetries    int
	retryInterval time.Duration
	lock          tryLocker
	getConfig     func() *config.Config
	newClient     func(context.Context, time.Duration, bool) *http.Client
}

// NewFetcher 创建默认抓取器，复用全局 HTTP 连接池。
func NewFetcher() *Fetcher {
	return &Fetcher{
		apiURL:        config.DefaultAPIURL,
		timeout:       httpTimeout,
		maxRetries:    maxRetries,
		retryInterval: retryInterval,
		lock:          &taskMutex,
		getConfig:     config.Get,
		newClient:     httpclient.NewPooled,
	}
}

// FetchWithContext 使用配置好的抓取器获取数据。
func (f *Fetcher) FetchWithContext(ctx context.Context) (*model.ProcessedData, error) {
	if f == nil || f.lock == nil {
		return nil, errors.New("抓取器未初始化")
	}
	if !f.lock.TryLock() {
		return nil, ErrTaskRunning
	}
	defer f.lock.Unlock()

	attempts := max(f.maxRetries, 1)
	var lastErr error
	for attempt := 0; attempt < attempts; attempt++ {
		if ctx.Err() != nil {
			return nil, fmt.Errorf("%w: %w", ErrFetchingCancelled, ctx.Err())
		}

		if attempt > 0 {
			delay := retryDelay(f.retryInterval, attempt)
			log.Printf("[%s] 第 %d 次重试（等待 %v）...", logPrefix, attempt, delay)

			if err := waitRetry(ctx, delay); err != nil {
				return nil, fmt.Errorf("%w: %w", ErrFetchingCancelled, err)
			}
		}

		data, err := f.doFetchWithContext(ctx)
		if err == nil {
			return data, nil
		}
		lastErr = err
		log.Printf("[%s] 第 %d 次尝试失败: %v", logPrefix, attempt+1, err)

		if !shouldRetry(err) {
			break
		}
	}

	return nil, lastErr
}

func retryDelay(base time.Duration, attempt int) time.Duration {
	if base <= 0 {
		return 0
	}
	shift := min(max(attempt-1, 0), 10)
	delay := base << shift
	if delay <= 0 || delay > maxRetryBackoff {
		return maxRetryBackoff
	}
	return delay
}

func waitRetry(ctx context.Context, delay time.Duration) error {
	if delay <= 0 {
		return ctx.Err()
	}
	timer := time.NewTimer(delay)
	defer timer.Stop()

	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-timer.C:
		return nil
	}
}

func shouldRetry(err error) bool {
	if err == nil {
		return false
	}
	if errors.Is(err, ErrFetchingCancelled) ||
		errors.Is(err, context.Canceled) ||
		errors.Is(err, context.DeadlineExceeded) ||
		errors.Is(err, model.ErrValidation) ||
		errors.Is(err, errBodyTooLarge) {
		return false
	}

	var statusErr *httpStatusError
	if errors.As(err, &statusErr) {
		return statusErr.StatusCode == http.StatusTooManyRequests || statusErr.StatusCode >= http.StatusInternalServerError
	}

	return true
}

// doFetchWithContext 执行HTTP请求获取数据
func (f *Fetcher) doFetchWithContext(ctx context.Context) (*model.ProcessedData, error) {
	log.Printf("[%s] 开始爬取IYUU数据...", logPrefix)

	req, err := http.NewRequestWithContext(ctx, http.MethodGet, f.apiURL, nil)
	if err != nil {
		return nil, fmt.Errorf("创建HTTP请求失败: %w", err)
	}

	insecureSkipVerify := false
	if f.getConfig != nil {
		if cfg := f.getConfig(); cfg != nil {
			insecureSkipVerify = cfg.InsecureSkipVerify
		}
	}

	clientFactory := f.newClient
	if clientFactory == nil {
		clientFactory = httpclient.NewPooled
	}
	client := clientFactory(ctx, f.timeout, insecureSkipVerify)
	resp, err := client.Do(req)
	if err != nil {
		if ctx.Err() != nil {
			return nil, fmt.Errorf("%w: %w", ErrFetchingCancelled, ctx.Err())
		}
		return nil, fmt.Errorf("获取数据失败: %w", err)
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK {
		// 排空少量错误体，便于底层 Transport 复用 Keep-Alive 连接
		_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, maxDrainBytes))
		return nil, &httpStatusError{StatusCode: resp.StatusCode}
	}

	body, err := readBodyWithLimit(resp.Body, resp.ContentLength, maxResponseBodyBytes)
	if err != nil {
		return nil, err
	}

	log.Printf("[%s] 数据获取成功（%d 字节）", logPrefix, len(body))

	processed := parseResponse(string(body))
	if err := processed.Validate(); err != nil {
		log.Printf("[%s] 数据验证失败: %v", logPrefix, err)
		return nil, err
	}

	return &processed, nil
}

func readBodyWithLimit(r io.Reader, contentLength, limit int64) ([]byte, error) {
	if contentLength > limit {
		return nil, fmt.Errorf("%w: %d > %d", errBodyTooLarge, contentLength, limit)
	}

	limited := io.LimitReader(r, limit+1)
	var buf bytes.Buffer
	if contentLength > 0 {
		buf.Grow(int(min(contentLength+1, 256*1024)))
	}
	if _, err := buf.ReadFrom(limited); err != nil {
		return nil, fmt.Errorf("读取响应体失败: %w", err)
	}
	if int64(buf.Len()) > limit {
		return nil, fmt.Errorf("%w: > %d 字节", errBodyTooLarge, limit)
	}
	return buf.Bytes(), nil
}

// parseResponse 流式解析原始文本为结构化数据，避免正则与全量 Split 分配。
func parseResponse(rawData string) model.ProcessedData {
	timeLine, rest, _ := nextLine(rawData)
	// 跳过时间行后的空行（等价于原 dataStartLine = 2）
	_, rest, _ = nextLine(rest)

	var items []model.SiteItem
	if rest != "" {
		estimatedLines := strings.Count(rest, "\n")
		if rest[len(rest)-1] != '\n' {
			estimatedLines++
		}
		if capItems := estimatedLines / linesPerItem; capItems > 0 {
			items = make([]model.SiteItem, 0, capItems)
		}
	}

	skippedCount := 0
	remainingLines := 0

	for rest != "" {
		line0, next1, ok0 := nextLine(rest)
		if !ok0 {
			break
		}
		line1, next2, ok1 := nextLine(next1)
		if !ok1 {
			remainingLines = 1
			break
		}
		line2, next3, ok2 := nextLine(next2)
		if !ok2 {
			remainingLines = 2
			break
		}
		rest = next3

		siteName, siteID, ok := parseSiteLine(line0)
		if !ok {
			skippedCount++
			continue
		}

		items = append(items, model.SiteItem{
			SiteName:    siteName,
			SiteID:      siteID,
			Duplication: extractFieldValue(line1),
			Size:        extractFieldValue(line2),
			ID:          len(items) + 1,
		})
	}

	logParsingWarnings(remainingLines, skippedCount)
	log.Printf("[%s] 数据解析完成（%d 条）", logPrefix, len(items))

	return model.ProcessedData{
		Time:  extractTime(timeLine),
		Items: items,
	}
}

// nextLine 按 \n 切分下一行并去除可选的 \r，零分配且不产生末尾空幽灵行。
func nextLine(s string) (line, rest string, ok bool) {
	if s == "" {
		return "", "", false
	}
	if idx := strings.IndexByte(s, '\n'); idx >= 0 {
		return strings.TrimSuffix(s[:idx], "\r"), s[idx+1:], true
	}
	return strings.TrimSuffix(s, "\r"), "", true
}

// normalizeLineEndings 统一换行符为\n
func normalizeLineEndings(s string) string {
	return strings.ReplaceAll(s, "\r\n", "\n")
}

// parseSiteLine 零分配解析 "站名：<name> 【ID：<digits>】"，等价于非贪婪正则匹配。
func parseSiteLine(line string) (siteName, siteID string, ok bool) {
	nameIdx := strings.Index(line, siteNamePrefix)
	if nameIdx < 0 {
		return "", "", false
	}
	afterName := line[nameIdx+len(siteNamePrefix):]

	searchFrom := 0
	for {
		idRel := strings.Index(afterName[searchFrom:], siteIDPrefix)
		if idRel < 0 {
			return "", "", false
		}
		idMarkerStart := searchFrom + idRel
		idStart := idMarkerStart + len(siteIDPrefix)
		endRel := strings.Index(afterName[idStart:], siteIDSuffix)
		if endRel < 0 {
			return "", "", false
		}
		candidateID := afterName[idStart : idStart+endRel]
		if isASCIIDigits(candidateID) {
			return afterName[:idMarkerStart], candidateID, true
		}
		searchFrom = idStart
	}
}

func isASCIIDigits(s string) bool {
	if len(s) == 0 {
		return false
	}
	for i := 0; i < len(s); i++ {
		if s[i] < '0' || s[i] > '9' {
			return false
		}
	}
	return true
}

// extractFieldValue 从"字段名：值"格式中提取值
func extractFieldValue(line string) string {
	_, value, ok := strings.Cut(line, fieldSeparator)
	if ok {
		return strings.TrimSpace(value)
	}
	return ""
}

// logParsingWarnings 记录解析警告
func logParsingWarnings(remainingLines, skippedCount int) {
	if remainingLines != 0 {
		log.Printf("[%s] 警告：剩余 %d 行未处理", logPrefix, remainingLines)
	}
	if skippedCount > 0 {
		log.Printf("[%s] 警告：跳过 %d 条格式错误的数据", logPrefix, skippedCount)
	}
}

// extractTime 提取时间字符串，去除前缀和后缀
func extractTime(rawTime string) string {
	rawTime = strings.TrimPrefix(rawTime, timePrefix)
	if value, _, ok := strings.Cut(rawTime, timeSuffix); ok {
		return value
	}
	return rawTime
}

// PreloadData 启动时预加载数据
func PreloadData(store storage.DataStore) {
	if store == nil {
		log.Println("[爬虫] 存储实例为空，跳过预加载")
		return
	}
	log.Println("[爬虫] 检查是否需要预加载数据...")

	ctx, cancel := context.WithTimeout(context.Background(), preloadTimeout)
	defer cancel()

	if !checkDataLoadRequired(ctx, store) {
		log.Println("[爬虫] SQLite中已有新鲜数据，无需预加载")
		return
	}

	log.Println("[爬虫] SQLite中无数据或数据过期，开始预加载...")
	NewFetcher().PreloadData(ctx, store)
}

// checkDataLoadRequired 检查是否需要加载数据
func checkDataLoadRequired(ctx context.Context, store storage.DataStore) bool {
	exists, err := store.DataExists(ctx)
	if err != nil || !exists {
		if err != nil {
			log.Printf("[爬虫] 检查数据存在性失败: %v", err)
		}
		return true
	}

	isExpired, err := store.IsDataExpired(ctx)
	if err != nil {
		log.Printf("[爬虫] 检查数据过期失败: %v", err)
		return true
	}

	return isExpired
}

// PreloadData 预加载数据到指定 store。
func (f *Fetcher) PreloadData(ctx context.Context, store storage.DataStore) {
	if f == nil || store == nil {
		log.Println("[爬虫] 抓取器或存储实例为空，跳过预加载")
		return
	}

	data, err := f.FetchWithContext(ctx)
	if err != nil {
		log.Printf("[爬虫] 预加载失败: %v", err)
		log.Printf("[爬虫] 提示：首次访问时会自动重试获取数据")
		return
	}
	if data == nil {
		log.Println("[爬虫] 预加载结果为空，保留旧数据")
		return
	}

	if err := store.SaveData(ctx, *data); err != nil {
		log.Printf("[爬虫] 保存预加载数据失败: %v", err)
		return
	}

	log.Printf("[爬虫] 预加载成功，已存入SQLite（共 %d 条记录）", len(data.Items))
}
