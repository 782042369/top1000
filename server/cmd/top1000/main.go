package main

import (
	"context"
	"flag"
	"fmt"
	"io"
	"log"
	"net/http"
	"os"
	"time"

	"github.com/joho/godotenv"
	"top1000/internal/config"
	"top1000/internal/server"
)

const (
	healthzURL         = "http://127.0.0.1:" + config.DefaultPort + "/healthz"
	healthcheckTimeout = 2 * time.Second
)

func main() {
	if err := run(os.Args[1:], func() error {
		_ = godotenv.Load()
		log.Println("[main] 环境变量已加载")
		return server.New().Start(context.Background())
	}, healthzURL); err != nil {
		log.Fatalf("退出失败: %v", err)
	}
}

func run(args []string, startServer func() error, probeURL string) error {
	fs := flag.NewFlagSet("top1000", flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	healthcheck := fs.Bool("healthcheck", false, "执行本地 /healthz 健康检查并退出")
	if err := fs.Parse(args); err != nil {
		return fmt.Errorf("解析命令行参数失败: %w", err)
	}

	if *healthcheck {
		return runHealthcheck(probeURL, healthcheckTimeout)
	}

	return startServer()
}

func runHealthcheck(probeURL string, timeout time.Duration) error {
	ctx, cancel := context.WithTimeout(context.Background(), timeout)
	defer cancel()

	req, err := http.NewRequestWithContext(ctx, http.MethodGet, probeURL, nil)
	if err != nil {
		return fmt.Errorf("创建健康检查请求失败: %w", err)
	}

	client := &http.Client{Timeout: timeout}
	resp, err := client.Do(req)
	if err != nil {
		return fmt.Errorf("健康检查请求失败: %w", err)
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("健康检查返回非 200 状态码: %d", resp.StatusCode)
	}
	return nil
}
