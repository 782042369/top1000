package model

import (
	"fmt"
	"testing"
)

func makeBenchmarkData(count int) ProcessedData {
	items := make([]SiteItem, count)
	for i := range items {
		items[i] = SiteItem{
			SiteName:    fmt.Sprintf("测试站点_%04d", i+1),
			SiteID:      fmt.Sprintf("%d", 1000+i),
			Duplication: "85.5%",
			Size:        "12.34 GB",
			ID:          i + 1,
		}
	}
	return ProcessedData{
		Time:  "2026-01-19 07:50:56",
		Items: items,
	}
}

func BenchmarkSiteItemValidate(b *testing.B) {
	item := SiteItem{
		SiteName:    "测试站点",
		SiteID:      "12345",
		Duplication: "85.5%",
		Size:        "12.34 GB",
		ID:          1,
	}
	b.ReportAllocs()
	for b.Loop() {
		if err := item.Validate(); err != nil {
			b.Fatal(err)
		}
	}
}

func BenchmarkProcessedDataValidate1000(b *testing.B) {
	data := makeBenchmarkData(1000)
	b.ReportAllocs()
	for b.Loop() {
		if err := data.Validate(); err != nil {
			b.Fatal(err)
		}
	}
}

func BenchmarkProcessedDataValidateInvalid(b *testing.B) {
	data := makeBenchmarkData(100)
	for i := 0; i < len(data.Items); i += 10 {
		data.Items[i].Size = "bad"
		data.Items[i].ID = 0
	}
	b.ReportAllocs()
	for b.Loop() {
		if err := data.Validate(); err == nil {
			b.Fatal("expected validation error")
		}
	}
}
