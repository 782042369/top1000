package config

import (
	"os"
	"strconv"
	"strings"
	"sync"
	"testing"
)

// resetConfig 重置配置（仅用于测试）
func resetConfig() {
	initOnce = sync.Once{}
	appConfig.Store((*Config)(nil))
}

func TestLoad(t *testing.T) {
	tests := []struct {
		name  string
		setup func() func()
		check func(*Config)
	}{
		{
			name: "从环境变量加载配置",
			setup: func() func() {
				os.Setenv("SQLITE_PATH", "/tmp/custom-top1000.db")
				os.Setenv("IYUU_SIGN", "test_sign")
				return func() {
					os.Unsetenv("SQLITE_PATH")
					os.Unsetenv("IYUU_SIGN")
				}
			},
			check: func(cfg *Config) {
				if cfg.SQLitePath != "/tmp/custom-top1000.db" {
					t.Errorf("SQLitePath = %q, want %q", cfg.SQLitePath, "/tmp/custom-top1000.db")
				}
				if cfg.IYYUSign != "test_sign" {
					t.Errorf("IYYUSign = %q, want %q", cfg.IYYUSign, "test_sign")
				}
			},
		},
		{
			name: "使用默认值",
			setup: func() func() {
				os.Unsetenv("SQLITE_PATH")
				os.Unsetenv("IYUU_SIGN")
				os.Unsetenv("INSECURE_SKIP_VERIFY")
				return func() {}
			},
			check: func(cfg *Config) {
				if cfg.SQLitePath != DefaultSQLitePath {
					t.Errorf("SQLitePath = %q, want %q", cfg.SQLitePath, DefaultSQLitePath)
				}
				if cfg.IYYUSign != "" {
					t.Errorf("IYYUSign = %q, want empty", cfg.IYYUSign)
				}
				if cfg.InsecureSkipVerify {
					t.Errorf("InsecureSkipVerify = true, want false")
				}
			},
		},
		{
			name: "SQLITE_PATH空白回退默认值且忽略布尔大小写",
			setup: func() func() {
				os.Setenv("SQLITE_PATH", "   ")
				os.Setenv("INSECURE_SKIP_VERIFY", " TRUE ")
				return func() {
					os.Unsetenv("SQLITE_PATH")
					os.Unsetenv("INSECURE_SKIP_VERIFY")
				}
			},
			check: func(cfg *Config) {
				if cfg.SQLitePath != DefaultSQLitePath {
					t.Errorf("SQLitePath = %q, want %q", cfg.SQLitePath, DefaultSQLitePath)
				}
				if !cfg.InsecureSkipVerify {
					t.Errorf("InsecureSkipVerify = false, want true")
				}
			},
		},
		{
			name: "INSECURE_SKIP_VERIFY 支持 false",
			setup: func() func() {
				os.Setenv("INSECURE_SKIP_VERIFY", "false")
				return func() { os.Unsetenv("INSECURE_SKIP_VERIFY") }
			},
			check: func(cfg *Config) {
				if cfg.InsecureSkipVerify {
					t.Errorf("InsecureSkipVerify = true, want false")
				}
			},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			resetConfig()
			cleanup := tt.setup()
			defer cleanup()

			tt.check(Load())
		})
	}
}

func TestValidate(t *testing.T) {
	tests := []struct {
		name        string
		cfg         *Config
		wantErr     bool
		errContains string
	}{
		{
			name:    "有效配置",
			cfg:     &Config{SQLitePath: DefaultSQLitePath},
			wantErr: false,
		},
		{
			name:        "SQLITE_PATH为空",
			cfg:         &Config{SQLitePath: "   "},
			wantErr:     true,
			errContains: "SQLITE_PATH",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			appConfig.Store(tt.cfg)
			defer resetConfig()

			err := Validate()
			if (err != nil) != tt.wantErr {
				t.Fatalf("Validate() error = %v, wantErr %v", err, tt.wantErr)
			}
			if err != nil && tt.errContains != "" && !strings.Contains(err.Error(), tt.errContains) {
				t.Fatalf("Validate() error = %v, want contains %q", err, tt.errContains)
			}
		})
	}
}

func TestGet(t *testing.T) {
	t.Run("首次调用返回配置", func(t *testing.T) {
		resetConfig()
		if Get() == nil {
			t.Error("Get() 返回 nil")
		}
	})

	t.Run("多次调用返回相同实例(单例模式)", func(t *testing.T) {
		resetConfig()
		if Get() != Get() {
			t.Error("Get() 未遵循单例模式，返回了不同实例")
		}
	})

	t.Run("ValidationError空值与nil安全", func(t *testing.T) {
		var nilErr *ValidationError
		if got := nilErr.Error(); got != "" {
			t.Errorf("nil ValidationError.Error() = %q, want empty", got)
		}
		emptyErr := &ValidationError{}
		if got := emptyErr.Error(); got != "" {
			t.Errorf("empty ValidationError.Error() = %q, want empty", got)
		}
	})

	t.Run("并发调用Get无竞态", func(t *testing.T) {
		resetConfig()
		var wg sync.WaitGroup
		results := make([]*Config, 16)
		for i := range results {
			wg.Add(1)
			go func(idx int) {
				defer wg.Done()
				results[idx] = Get()
			}(i)
		}
		wg.Wait()
		for i := 1; i < len(results); i++ {
			if results[i] != results[0] {
				t.Fatalf("results[%d] != results[0]", i)
			}
		}
	})
}

func TestGetEnvGeneric(t *testing.T) {
	tests := []struct {
		name         string
		key          string
		defaultValue int
		setup        func() func()
		want         int
	}{
		{
			name:         "环境变量存在且有效",
			key:          "TEST_VAR",
			defaultValue: 0,
			setup: func() func() {
				os.Setenv("TEST_VAR", "5")
				return func() { os.Unsetenv("TEST_VAR") }
			},
			want: 5,
		},
		{
			name:         "环境变量不存在，返回默认值",
			key:          "TEST_VAR",
			defaultValue: 10,
			setup:        func() func() { return func() {} },
			want:         10,
		},
		{
			name:         "环境变量无效，返回默认值",
			key:          "TEST_VAR",
			defaultValue: 10,
			setup: func() func() {
				os.Setenv("TEST_VAR", "invalid")
				return func() { os.Unsetenv("TEST_VAR") }
			},
			want: 10,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			cleanup := tt.setup()
			defer cleanup()

			parser := func(s string) (int, bool) {
				i, err := strconv.Atoi(s)
				return i, err == nil
			}
			if got := getEnvGeneric(tt.key, tt.defaultValue, parser); got != tt.want {
				t.Errorf("getEnvGeneric() = %v, want %v", got, tt.want)
			}
		})
	}
}
