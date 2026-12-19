package crawler

import (
	"fmt"
	"io"
	"log"
	"strings"
	"testing"
)

func makeBenchmarkPayload(count int, crlf bool) string {
	sep := "\n"
	if crlf {
		sep = "\r\n"
	}
	var sb strings.Builder
	sb.Grow(count * 96)
	sb.WriteString("create time 2026-01-19 07:50:56 by iyuu")
	sb.WriteString(sep)
	sb.WriteString(sep)
	for i := 1; i <= count; i++ {
		fmt.Fprintf(&sb, "站名：测试站点_%04d 【ID：%d】%s重复度：85.5%%%s文件大小：12.34 GB%s", i, 1000+i, sep, sep, sep)
	}
	return sb.String()
}

func BenchmarkParseResponse1000LF(b *testing.B) {
	oldOut := log.Writer()
	log.SetOutput(io.Discard)
	defer log.SetOutput(oldOut)
	payload := makeBenchmarkPayload(1000, false)
	b.SetBytes(int64(len(payload)))
	b.ReportAllocs()
	for b.Loop() {
		data := parseResponse(payload)
		if len(data.Items) != 1000 {
			b.Fatalf("got %d items, want 1000", len(data.Items))
		}
	}
}

func BenchmarkParseResponse1000CRLF(b *testing.B) {
	oldOut := log.Writer()
	log.SetOutput(io.Discard)
	defer log.SetOutput(oldOut)
	payload := makeBenchmarkPayload(1000, true)
	b.SetBytes(int64(len(payload)))
	b.ReportAllocs()
	for b.Loop() {
		data := parseResponse(payload)
		if len(data.Items) != 1000 {
			b.Fatalf("got %d items, want 1000", len(data.Items))
		}
	}
}
