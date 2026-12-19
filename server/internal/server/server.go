package server

import (
	"context"
	"errors"
	"fmt"
	"log"
	"net"
	"net/http"
	"os"
	"os/signal"
	"path/filepath"
	"strings"
	"sync"
	"syscall"
	"time"

	"top1000/internal/api"
	"top1000/internal/config"
	"top1000/internal/httpclient"
	"top1000/internal/storage"

	"github.com/gofiber/fiber/v2"
	"github.com/gofiber/fiber/v2/middleware/compress"
	"github.com/gofiber/fiber/v2/middleware/recover"
)

const (
	appName                = "Top1000"
	healthzPath            = "/healthz"
	requestBodyLimit       = 1 * 1024 * 1024
	defaultReadTimeout     = 10 * time.Second
	defaultWriteTimeout    = 10 * time.Second
	defaultIdleTimeout     = 60 * time.Second
	defaultPreloadTimeout  = 22 * time.Second // 对齐 crawler 2 次尝试 + 退避的预加载预算
	defaultStaticCacheTime = 10 * time.Second
	defaultShutdownTimeout = 30 * time.Second

	oneYearMaxAge          = "public, max-age=31536000"
	immutableOneYearMaxAge = "public, max-age=31536000, immutable"
	noCache                = "no-cache, no-store, must-revalidate"
	noStore                = "no-store"
	contentTypeJSONUTF8    = "application/json; charset=utf-8"
	separatorLength        = 40

	defaultCSPHeader = "default-src 'self'; " +
		"script-src 'self' 'unsafe-inline' 'unsafe-eval' https://log.939593.xyz; " +
		"img-src 'self' data: https: https://lsky.939593.xyz:11111; " +
		"style-src 'self' 'unsafe-inline'; " +
		"connect-src 'self' https://log.939593.xyz; " +
		"base-uri 'self'; frame-ancestors 'none'; object-src 'none';"
)

var healthzPayload = []byte(`{"status":"ok"}`)

// Server 服务器结构体（保持状态，方便测试和优雅关闭）
type Server struct {
	app          *fiber.App
	store        *storage.SQLiteStore
	handler      *api.Handler
	cfg          *config.Config
	listenAddr   string
	shutdownCtx  context.Context
	cancel       context.CancelFunc
	shutdownOnce sync.Once
	shutdownErr  error
	wg           sync.WaitGroup
}

// New 创建一个新的服务器实例（不自动启动）
func New() *Server {
	cfg := config.Get()
	ctx, cancel := context.WithCancel(context.Background())

	return &Server{
		cfg:         cfg,
		listenAddr:  ":" + config.DefaultPort,
		shutdownCtx: ctx,
		cancel:      cancel,
	}
}

// Start 启动Web服务器（支持优雅关闭）
// 这个方法会阻塞直到服务关闭或发生错误
func (s *Server) Start(ctx context.Context) error {
	if err := config.Validate(); err != nil {
		s.cancel()
		return fmt.Errorf("配置验证失败: %w", err)
	}

	separator := strings.Repeat("=", separatorLength)
	log.Println(separator)
	log.Println("   Top1000 服务正在启动...")
	log.Println(separator)

	log.Println("正在初始化SQLite存储...")
	store, err := storage.InitSQLite(s.cfg.SQLitePath)
	if err != nil {
		s.cancel()
		return fmt.Errorf("SQLite初始化失败: %w", err)
	}
	s.store = store
	log.Println("SQLite初始化成功")

	s.app = s.createApp()

	// 先同步绑定端口，确保端口冲突等启动错误立即暴露且不会误打印启动成功日志。
	ln, err := net.Listen("tcp", s.listenAddr)
	if err != nil {
		s.shutdown()
		return fmt.Errorf("监听端口失败 (%s): %w", s.listenAddr, err)
	}

	s.printStartupInfo()

	// 端口就绪后异步预加载数据，避免外部 API 抖动阻塞启动与 /healthz。
	s.startAsyncPreload()

	shutdownCh := make(chan error, 2)
	waitCtx, cancelWait := context.WithCancel(ctx)
	defer cancelWait()

	go func() {
		shutdownCh <- s.waitForShutdown(waitCtx)
	}()

	go func() {
		if err := s.app.Listener(ln); err != nil && !errors.Is(err, http.ErrServerClosed) {
			shutdownCh <- fmt.Errorf("服务启动失败: %w", err)
		}
	}()

	var runErr error
	select {
	case runErr = <-shutdownCh:
	case <-s.shutdownCtx.Done():
	}

	cancelWait()
	s.shutdown()
	return runErr
}

func (s *Server) startAsyncPreload() {
	if s.store == nil || s.handler == nil {
		return
	}

	s.wg.Add(1)
	go func() {
		defer s.wg.Done()

		preloadCtx, cancel := context.WithTimeout(s.shutdownCtx, defaultPreloadTimeout)
		defer cancel()

		if err := s.handler.WarmupTop1000(preloadCtx); err != nil && preloadCtx.Err() == nil {
			log.Printf("[爬虫] 后台预加载失败: %v（首次请求时会自动重试）", err)
		}
	}()
}

// Shutdown 主动关闭服务器
func (s *Server) Shutdown(ctx context.Context) error {
	s.cancel()
	return s.shutdownWithTimeout(ctx)
}

// shutdownWithTimeout 带超时的幂等关闭（顺序：取消后台任务 -> 排空 HTTP -> 等待后台 -> 关闭 SQLite）
func (s *Server) shutdownWithTimeout(ctx context.Context) error {
	s.shutdownOnce.Do(func() {
		s.cancel()

		shutdownCtx, cancel := context.WithTimeout(ctx, defaultShutdownTimeout)
		defer cancel()

		var errs []error
		if s.app != nil {
			if err := s.app.ShutdownWithContext(shutdownCtx); err != nil {
				log.Printf("服务关闭失败: %v", err)
				errs = append(errs, err)
			}
		}

		if err := s.waitBackgroundTasks(shutdownCtx); err != nil {
			log.Printf("等待后台任务结束超时: %v", err)
			errs = append(errs, err)
		}

		log.Println("正在关闭SQLite连接...")
		if err := storage.CloseSQLite(); err != nil {
			log.Printf("关闭SQLite连接失败: %v", err)
			errs = append(errs, err)
		} else {
			log.Println("SQLite连接已关闭")
		}

		httpclient.CloseIdleConnections()

		s.shutdownErr = errors.Join(errs...)
		if s.shutdownErr == nil {
			log.Println("服务已安全关闭")
		}
	})
	return s.shutdownErr
}

func (s *Server) waitBackgroundTasks(ctx context.Context) error {
	done := make(chan struct{})
	go func() {
		s.wg.Wait()
		close(done)
	}()

	select {
	case <-done:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

// shutdown 内部关闭方法
func (s *Server) shutdown() {
	ctx, cancel := context.WithTimeout(context.Background(), defaultShutdownTimeout)
	defer cancel()

	if err := s.shutdownWithTimeout(ctx); err != nil {
		log.Printf("关闭过程中发生错误: %v", err)
	}
}

// waitForShutdown 等待系统信号
func (s *Server) waitForShutdown(ctx context.Context) error {
	sigChan := make(chan os.Signal, 1)
	signal.Notify(sigChan, syscall.SIGINT, syscall.SIGTERM)
	defer signal.Stop(sigChan)

	select {
	case sig := <-sigChan:
		log.Printf("收到信号 %v，正在优雅关闭...", sig)
		return nil
	case <-ctx.Done():
		if errors.Is(ctx.Err(), context.Canceled) {
			return nil
		}
		log.Println("收到取消请求，正在关闭...")
		return ctx.Err()
	}
}

// createApp 创建Fiber应用并配置中间件和路由
func (s *Server) createApp() *fiber.App {
	app := fiber.New(fiber.Config{
		AppName:               appName,
		StrictRouting:         true,
		BodyLimit:             requestBodyLimit,
		ReadTimeout:           defaultReadTimeout,
		WriteTimeout:          defaultWriteTimeout,
		IdleTimeout:           defaultIdleTimeout,
		DisableStartupMessage: true,
		ErrorHandler:          customErrorHandler,
	})

	s.setupMiddleware(app)
	s.setupRoutes(app)

	return app
}

// customErrorHandler 自定义错误处理器
func customErrorHandler(c *fiber.Ctx, err error) error {
	code := fiber.StatusInternalServerError
	message := "内部服务器错误"

	var e *fiber.Error
	if errors.As(err, &e) {
		code = e.Code
		if e.Message != "" {
			message = e.Message
		}
	}

	log.Printf("请求错误: %s %s - %d - %v",
		c.Method(),
		c.Path(),
		code,
		err,
	)

	return c.Status(code).JSON(fiber.Map{
		"error": message,
	})
}

// setupMiddleware 配置中间件
func (s *Server) setupMiddleware(app *fiber.App) {
	app.Use(recover.New())
	app.Use(loggerMiddleware())
	app.Use(securityHeadersMiddleware())
	app.Use(compress.New(compress.Config{
		Level: compress.LevelDefault,
		Next: func(c *fiber.Ctx) bool {
			return c.Path() == healthzPath
		},
	}))
}

// loggerMiddleware 日志中间件（去除重复时间戳，跳过 /healthz 正常探针日志）
func loggerMiddleware() fiber.Handler {
	return func(c *fiber.Ctx) error {
		start := time.Now()
		err := c.Next()
		status := c.Response().StatusCode()
		if c.Path() == healthzPath && status == fiber.StatusOK {
			return err
		}
		log.Printf("%s %s - %d - %v",
			c.Method(),
			c.Path(),
			status,
			time.Since(start),
		)
		return err
	}
}

// securityHeadersMiddleware 安全响应头中间件
func securityHeadersMiddleware() fiber.Handler {
	return func(c *fiber.Ctx) error {
		c.Set("X-XSS-Protection", "1; mode=block")
		c.Set("X-Content-Type-Options", "nosniff")
		c.Set("X-Frame-Options", "DENY")
		c.Set("Referrer-Policy", "strict-origin-when-cross-origin")
		c.Set("Permissions-Policy", "camera=(), microphone=(), geolocation=()")
		c.Set("Content-Security-Policy", defaultCSPHeader)
		return c.Next()
	}
}

// setupRoutes 配置路由
func (s *Server) setupRoutes(app *fiber.App) {
	app.Get(healthzPath, handleHealthz)

	handler := api.NewHandler(
		s.store,
		s.store,
		s.store,
	)
	handler.SetBaseContext(s.shutdownCtx)
	handler.RegisterRoutes(app)
	s.handler = handler

	app.Static("/", config.DefaultWebDistDir, fiber.Static{
		Compress:       false,
		Browse:         false,
		CacheDuration:  defaultStaticCacheTime,
		MaxAge:         0,
		ModifyResponse: setCacheHeaders,
	})
}

func handleHealthz(c *fiber.Ctx) error {
	c.Set(fiber.HeaderCacheControl, noStore)
	c.Set(fiber.HeaderContentType, contentTypeJSONUTF8)
	return c.Send(healthzPayload)
}

// setCacheHeaders 设置静态文件缓存头
func setCacheHeaders(c *fiber.Ctx) error {
	path := c.Path()
	isHTML := strings.EqualFold(filepath.Ext(path), ".html") || path == "/" || strings.HasSuffix(path, "/")
	status := c.Response().StatusCode()

	if !isHTML && (status == fiber.StatusOK || status == fiber.StatusNotModified) {
		if isImmutableAssetPath(path) {
			c.Response().Header.Set(fiber.HeaderCacheControl, immutableOneYearMaxAge)
		} else {
			c.Response().Header.Set(fiber.HeaderCacheControl, oneYearMaxAge)
		}
		return nil
	}

	// HTML 文件或错误状态：禁止缓存
	c.Response().Header.Set(fiber.HeaderCacheControl, noCache)
	c.Response().Header.Set("Pragma", "no-cache")
	c.Response().Header.Set("Expires", "0")
	return nil
}

// isImmutableAssetPath 匹配 Vite 产出的带 hash 静态资源目录（/js/、/css/、/assets/）。
func isImmutableAssetPath(path string) bool {
	return strings.HasPrefix(path, "/assets/") ||
		strings.HasPrefix(path, "/js/") ||
		strings.HasPrefix(path, "/css/")
}

// printStartupInfo 打印启动信息
func (s *Server) printStartupInfo() {
	separator := strings.Repeat("=", separatorLength)
	log.Println(separator)
	log.Printf("服务已启动，监听地址: %s", s.listenAddr)
	log.Printf("存储方式: SQLite (%s)", s.cfg.SQLitePath)
	log.Println("缓存策略: 内存预序列化 + Gzip 预压缩 + ETag/304")
	log.Println("安全措施: 安全响应头、CSP、关闭目录浏览")
	log.Println("健康检查: GET " + healthzPath)
	log.Println("优雅关闭: 已启用（SIGINT/SIGTERM）")
	log.Println(separator)
}
