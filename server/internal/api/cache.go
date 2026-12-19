package api

import (
	"bytes"
	"compress/gzip"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"strconv"
	"strings"
	"sync"
	"time"
)

const (
	// minPrecompressBytes 与 fasthttp 压缩阈值保持一致，避免对小响应浪费空间。
	minPrecompressBytes = 1024
	// sha256ETagBytes 截取 SHA-256 前 16 字节（128 位）生成弱 ETag。
	sha256ETagBytes = 16
)

// cachedResponse 是发布后不可变的响应快照，可被多个并发请求零拷贝读取。
type cachedResponse struct {
	payload     []byte
	gzipPayload []byte
	etag        string
	dataTime    string
	signDigest  [sha256.Size]byte
	checkedAt   time.Time
	validUntil  time.Time
}

func (c *cachedResponse) isValid(now time.Time) bool {
	return c != nil && now.Before(c.validUntil)
}

func (c *cachedResponse) withWindow(checkedAt, validUntil time.Time) *cachedResponse {
	cloned := *c
	cloned.checkedAt = checkedAt
	cloned.validUntil = validUntil
	return &cloned
}

func buildCachedResponse(raw []byte, dataTime string, signDigest [sha256.Size]byte, checkedAt, validUntil time.Time) *cachedResponse {
	// 独立拷贝一份只读字节切片，防止调用方复用底层数组污染缓存。
	payload := make([]byte, len(raw))
	copy(payload, raw)

	return &cachedResponse{
		payload:     payload,
		gzipPayload: precompressGzip(payload),
		etag:        buildETag(payload),
		dataTime:    dataTime,
		signDigest:  signDigest,
		checkedAt:   checkedAt,
		validUntil:  validUntil,
	}
}

func buildETag(payload []byte) string {
	sum := sha256.Sum256(payload)
	var encoded [sha256ETagBytes * 2]byte
	hex.Encode(encoded[:], sum[:sha256ETagBytes])
	return `W/"` + string(encoded[:]) + `"`
}

func precompressGzip(payload []byte) []byte {
	if len(payload) < minPrecompressBytes {
		return nil
	}

	var buf bytes.Buffer
	buf.Grow(len(payload) / 3)

	gw, err := gzip.NewWriterLevel(&buf, gzip.DefaultCompression)
	if err != nil {
		return nil
	}
	if _, err := gw.Write(payload); err != nil {
		_ = gw.Close()
		return nil
	}
	if err := gw.Close(); err != nil {
		return nil
	}
	if buf.Len() >= len(payload) {
		return nil
	}
	return buf.Bytes()
}

// etagMatches 按 RFC 9110 弱比较规则判断 If-None-Match 是否命中目标 ETag。
func etagMatches(ifNoneMatch, etag string) bool {
	if ifNoneMatch == "" || etag == "" {
		return false
	}

	target := stripWeakPrefix(strings.TrimSpace(etag))
	if target == "" {
		return false
	}

	for part := range strings.SplitSeq(ifNoneMatch, ",") {
		candidate := strings.TrimSpace(part)
		if candidate == "" {
			continue
		}
		if candidate == "*" {
			return true
		}
		if stripWeakPrefix(candidate) == target {
			return true
		}
	}
	return false
}

func stripWeakPrefix(tag string) string {
	return strings.TrimPrefix(tag, "W/")
}

// acceptsGzip 判断 Accept-Encoding 是否允许返回 gzip 编码。
// 遵循显式编码优先于通配符 "*"，且 q=0 表示明确拒绝。
func acceptsGzip(header string) bool {
	if header == "" {
		return false
	}

	explicitFound := false
	explicitAllowed := false
	wildcardFound := false
	wildcardAllowed := false

	for part := range strings.SplitSeq(header, ",") {
		token := strings.TrimSpace(part)
		if token == "" {
			continue
		}

		name, params, hasParams := strings.Cut(token, ";")
		name = strings.ToLower(strings.TrimSpace(name))
		q := 1.0
		if hasParams {
			var ok bool
			q, ok = parseQuality(params)
			if !ok {
				continue
			}
		}

		switch name {
		case "gzip", "x-gzip":
			explicitFound = true
			explicitAllowed = q > 0
		case "*":
			wildcardFound = true
			wildcardAllowed = q > 0
		}
	}

	if explicitFound {
		return explicitAllowed
	}
	if wildcardFound {
		return wildcardAllowed
	}
	return false
}

func parseQuality(params string) (float64, bool) {
	for param := range strings.SplitSeq(params, ";") {
		key, value, ok := strings.Cut(param, "=")
		if !ok {
			continue
		}
		if strings.EqualFold(strings.TrimSpace(key), "q") {
			q, err := strconv.ParseFloat(strings.TrimSpace(value), 64)
			if err != nil || q < 0 || q > 1 {
				return 0, false
			}
			return q, true
		}
	}
	return 1.0, true
}

type flightCall[T any] struct {
	done    chan struct{}
	waiters int
	val     T
	err     error
}

// singleflightGroup 合并同 key 并发回源，并允许调用方独立取消等待而不中断 leader。
type singleflightGroup[T any] struct {
	mu    sync.Mutex
	calls map[string]*flightCall[T]
}

func (g *singleflightGroup[T]) Do(
	waitCtx context.Context,
	leaderBaseCtx context.Context,
	leaderTimeout time.Duration,
	key string,
	fn func(context.Context) (T, error),
) (T, error) {
	g.mu.Lock()
	if g.calls == nil {
		g.calls = make(map[string]*flightCall[T])
	}
	if call, exists := g.calls[key]; exists {
		call.waiters++
		g.mu.Unlock()
		select {
		case <-call.done:
			return call.val, call.err
		case <-waitCtx.Done():
			var zero T
			return zero, waitCtx.Err()
		}
	}

	call := &flightCall[T]{done: make(chan struct{}), waiters: 1}
	g.calls[key] = call
	g.mu.Unlock()

	go func() {
		leaderCtx, cancel := context.WithTimeout(leaderBaseCtx, leaderTimeout)
		defer func() {
			cancel()
			if r := recover(); r != nil {
				call.err = fmt.Errorf("并发刷新任务 panic: %v", r)
			}
			g.mu.Lock()
			delete(g.calls, key)
			close(call.done)
			g.mu.Unlock()
		}()
		call.val, call.err = fn(leaderCtx)
	}()

	select {
	case <-call.done:
		return call.val, call.err
	case <-waitCtx.Done():
		var zero T
		return zero, waitCtx.Err()
	}
}
