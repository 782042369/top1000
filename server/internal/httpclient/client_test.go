package httpclient

import (
	"context"
	"crypto/tls"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

func TestNewUsesExplicitTimeoutWithoutDeadline(t *testing.T) {
	client := New(context.Background(), 5*time.Second, false)

	if client.Timeout != 5*time.Second {
		t.Fatalf("Timeout = %v, want %v", client.Timeout, 5*time.Second)
	}
	if client.Transport != nil {
		t.Fatalf("Transport = %v, want nil", client.Transport)
	}
}

func TestNewUsesEarlierContextDeadline(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 50*time.Millisecond)
	defer cancel()

	client := New(ctx, 5*time.Second, false)
	if client.Timeout <= 0 || client.Timeout > 50*time.Millisecond {
		t.Fatalf("Timeout = %v, want within (0, 50ms]", client.Timeout)
	}
}

func TestNewKeepsExplicitTimeoutWhenDeadlineIsLater(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	client := New(ctx, 100*time.Millisecond, false)
	if client.Timeout != 100*time.Millisecond {
		t.Fatalf("Timeout = %v, want %v", client.Timeout, 100*time.Millisecond)
	}
}

func TestNewEnablesInsecureSkipVerify(t *testing.T) {
	client := New(context.Background(), time.Second, true)

	transport, ok := client.Transport.(*http.Transport)
	if !ok {
		t.Fatalf("Transport 类型 = %T, want *http.Transport", client.Transport)
	}
	if transport.TLSClientConfig == nil || !transport.TLSClientConfig.InsecureSkipVerify {
		t.Fatalf("TLSClientConfig = %+v, want InsecureSkipVerify=true", transport.TLSClientConfig)
	}
}

func TestNewDoesNotReuseSharedTLSConfig(t *testing.T) {
	client1 := New(context.Background(), time.Second, true)
	client2 := New(context.Background(), time.Second, true)

	transport1 := client1.Transport.(*http.Transport)
	transport2 := client2.Transport.(*http.Transport)
	if transport1.TLSClientConfig == transport2.TLSClientConfig {
		t.Fatal("TLSClientConfig 被共享，期望每次创建独立实例")
	}

	transport1.TLSClientConfig.MinVersion = tls.VersionTLS13
	if transport2.TLSClientConfig.MinVersion == tls.VersionTLS13 {
		t.Fatal("修改 client1 的 TLS 配置影响了 client2")
	}
}

func TestNewHandlesNilContextAndZeroTimeout(t *testing.T) {
	client := New(nil, 2*time.Second, false) //nolint:staticcheck // 验证 nil context 防护
	if client.Timeout != 2*time.Second {
		t.Fatalf("Timeout = %v, want %v", client.Timeout, 2*time.Second)
	}

	ctx, cancel := context.WithTimeout(context.Background(), 50*time.Millisecond)
	defer cancel()
	client2 := New(ctx, 0, false)
	if client2.Timeout <= 0 || client2.Timeout > 50*time.Millisecond {
		t.Fatalf("Timeout = %v, want within (0, 50ms]", client2.Timeout)
	}
}

func TestNewPooledReusesTransportAndConnection(t *testing.T) {
	c1 := NewPooled(context.Background(), time.Second, false)
	c2 := NewPooled(context.Background(), time.Second, false)
	if c1.Transport == nil || c1.Transport != c2.Transport {
		t.Fatal("NewPooled(false) 期望复用同一共享 Transport")
	}

	ci1 := NewPooled(context.Background(), time.Second, true)
	ci2 := NewPooled(context.Background(), time.Second, true)
	if ci1.Transport == nil || ci1.Transport != ci2.Transport {
		t.Fatal("NewPooled(true) 期望复用同一共享 Transport")
	}
	if ci1.Transport == c1.Transport {
		t.Fatal("安全与跳过验证模式不得共用同一 Transport")
	}

	var newConns atomic.Int64
	srv := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte("ok"))
	}))
	srv.Config.ConnState = func(_ net.Conn, state http.ConnState) {
		if state == http.StateNew {
			newConns.Add(1)
		}
	}
	srv.StartTLS()
	defer srv.Close()

	for range 2 {
		client := NewPooled(context.Background(), 2*time.Second, true)
		resp, err := client.Get(srv.URL)
		if err != nil {
			t.Fatalf("GET 失败: %v", err)
		}
		_, _ = io.Copy(io.Discard, resp.Body)
		_ = resp.Body.Close()
	}

	if got := newConns.Load(); got != 1 {
		t.Fatalf("新建连接数 = %d, want 1（期望复用 Keep-Alive TLS 连接）", got)
	}

	var wg sync.WaitGroup
	for range 8 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			_ = NewPooled(context.Background(), time.Second, false)
			_ = NewPooled(context.Background(), time.Second, true)
			CloseIdleConnections()
		}()
	}
	wg.Wait()
}
