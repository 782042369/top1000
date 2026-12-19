package httpclient

import (
	"context"
	"crypto/tls"
	"log"
	"net"
	"net/http"
	"sync"
	"sync/atomic"
	"time"
)

const (
	defaultDialTimeout         = 10 * time.Second
	defaultKeepAlive           = 30 * time.Second
	defaultMaxIdleConns        = 100
	defaultMaxIdleConnsPerHost = 10
	defaultMaxConnsPerHost     = 32
	defaultIdleConnTimeout     = 90 * time.Second
	defaultTLSHandshakeTimeout = 10 * time.Second
	defaultExpectContinue      = 1 * time.Second
)

var (
	secureTransportOnce   sync.Once
	secureTransport       atomic.Pointer[http.Transport]
	insecureTransportOnce sync.Once
	insecureTransport     atomic.Pointer[http.Transport]
)

// New 根据 context 和 TLS 配置创建 HTTP client。
// insecureSkipVerify 为 false 时使用 http.DefaultTransport（Transport 为 nil）；
// 为 true 时返回独立克隆且配置了连接池与超时参数的 *http.Transport，避免共享可变 TLSConfig。
func New(ctx context.Context, timeout time.Duration, insecureSkipVerify bool) *http.Client {
	client := &http.Client{Timeout: effectiveTimeout(ctx, timeout)}
	if insecureSkipVerify {
		client.Transport = newTransport(true)
	}
	return client
}

// NewPooled 创建复用全局连接池 Transport 的 HTTP client（按 TLS 验证模式隔离）。
// 适合高频或重复出站请求，避免每次重建 Transport 导致的连接泄漏与重复 TLS 握手。
func NewPooled(ctx context.Context, timeout time.Duration, insecureSkipVerify bool) *http.Client {
	return &http.Client{
		Timeout:   effectiveTimeout(ctx, timeout),
		Transport: sharedTransport(insecureSkipVerify),
	}
}

// CloseIdleConnections 关闭已初始化共享 Transport 中的空闲连接。
func CloseIdleConnections() {
	if t := secureTransport.Load(); t != nil {
		t.CloseIdleConnections()
	}
	if t := insecureTransport.Load(); t != nil {
		t.CloseIdleConnections()
	}
}

func effectiveTimeout(ctx context.Context, timeout time.Duration) time.Duration {
	actualTimeout := timeout
	if ctx == nil {
		return actualTimeout
	}
	if deadline, ok := ctx.Deadline(); ok {
		if remaining := time.Until(deadline); remaining > 0 && (actualTimeout <= 0 || remaining < actualTimeout) {
			actualTimeout = remaining
		}
	}
	return actualTimeout
}

func sharedTransport(insecureSkipVerify bool) *http.Transport {
	if insecureSkipVerify {
		insecureTransportOnce.Do(func() {
			log.Println("[httpclient] 警告：已启用 INSECURE_SKIP_VERIFY，跳过上游 TLS 证书校验")
			insecureTransport.Store(newTransport(true))
		})
		return insecureTransport.Load()
	}

	secureTransportOnce.Do(func() {
		secureTransport.Store(newTransport(false))
	})
	return secureTransport.Load()
}

func newTransport(insecureSkipVerify bool) *http.Transport {
	dialer := &net.Dialer{
		Timeout:   defaultDialTimeout,
		KeepAlive: defaultKeepAlive,
	}

	var transport *http.Transport
	if base, ok := http.DefaultTransport.(*http.Transport); ok {
		transport = base.Clone()
	} else {
		transport = &http.Transport{}
	}

	transport.Proxy = http.ProxyFromEnvironment
	transport.DialContext = dialer.DialContext
	transport.ForceAttemptHTTP2 = true
	transport.MaxIdleConns = defaultMaxIdleConns
	transport.MaxIdleConnsPerHost = defaultMaxIdleConnsPerHost
	transport.MaxConnsPerHost = defaultMaxConnsPerHost
	transport.IdleConnTimeout = defaultIdleConnTimeout
	transport.TLSHandshakeTimeout = defaultTLSHandshakeTimeout
	transport.ExpectContinueTimeout = defaultExpectContinue

	if insecureSkipVerify {
		transport.TLSClientConfig = &tls.Config{
			InsecureSkipVerify: true,
			MinVersion:         tls.VersionTLS12,
		}
	}

	return transport
}
