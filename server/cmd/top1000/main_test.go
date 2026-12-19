package main

import (
	"errors"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"
)

func TestRunHealthcheckSuccess(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/healthz" {
			t.Errorf("请求路径 = %q, want /healthz", r.URL.Path)
		}
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte(`{"status":"ok"}`))
	}))
	defer srv.Close()

	started := false
	err := run([]string{"-healthcheck"}, func() error {
		started = true
		return nil
	}, srv.URL+"/healthz")
	if err != nil {
		t.Fatalf("healthcheck 意外失败: %v", err)
	}
	if started {
		t.Fatal("-healthcheck 模式不应启动主服务")
	}
}

func TestRunHealthcheckNon200(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusServiceUnavailable)
	}))
	defer srv.Close()

	if err := runHealthcheck(srv.URL, time.Second); err == nil {
		t.Fatal("非 200 状态码应返回错误")
	}
}

func TestRunHealthcheckUnreachable(t *testing.T) {
	if err := runHealthcheck("http://127.0.0.1:1/healthz", 200*time.Millisecond); err == nil {
		t.Fatal("不可达地址应返回错误")
	}
}

func TestRunInvokesStartServerByDefault(t *testing.T) {
	wantErr := errors.New("start error")
	called := false
	err := run(nil, func() error {
		called = true
		return wantErr
	}, "http://127.0.0.1:1/healthz")
	if !called {
		t.Fatal("默认模式应调用 startServer")
	}
	if !errors.Is(err, wantErr) {
		t.Fatalf("返回错误 = %v, want %v", err, wantErr)
	}
}

func TestRunInvalidFlag(t *testing.T) {
	if err := run([]string{"-unknown-flag"}, func() error { return nil }, ""); err == nil {
		t.Fatal("未知参数应返回错误")
	}
}
