package model

import (
	"errors"
	"math"
	"strconv"
	"strings"
)

// ValidationErrors 验证错误集合，收集所有验证错误而非只返回第一个。
type ValidationErrors []string

// Error 实现 error 接口
func (ve ValidationErrors) Error() string {
	switch len(ve) {
	case 0:
		return ""
	case 1:
		return ve[0]
	}

	// 预估容量，减少中间字符串拼接分配
	size := 32 + len(ve)*4
	for _, msg := range ve {
		size += len(msg)
	}
	var sb strings.Builder
	sb.Grow(size)
	sb.WriteString("验证失败（")
	sb.WriteString(strconv.Itoa(len(ve)))
	sb.WriteString("个错误）:")
	for _, msg := range ve {
		sb.WriteString("\n- ")
		sb.WriteString(msg)
	}
	return sb.String()
}

// Is 支持 errors.Is(err, ErrValidation) 与 errors.Is(err, ValidationErrors{})。
func (ve ValidationErrors) Is(target error) bool {
	if target == ErrValidation {
		return true
	}
	_, ok := target.(ValidationErrors)
	return ok
}

// ErrValidation 验证错误哨兵值，方便 errors.Is 检查。
var ErrValidation = errors.New("验证失败")

// SiteItem 一条站点数据
type SiteItem struct {
	SiteName    string `json:"siteName"`
	SiteID      string `json:"siteid"`
	Duplication string `json:"duplication"`
	Size        string `json:"size"`
	ID          int    `json:"id"`
}

// Validate 验证单条数据正确性，收集所有验证错误。
func (s *SiteItem) Validate() error {
	errs := s.appendValidationErrors(nil, 0)
	if len(errs) > 0 {
		return errs
	}
	return nil
}

// appendValidationErrors 直接将条目错误追加到 errs，避免嵌套验证产生中间切片分配。
// itemIndex <= 0 时不添加条目序号前缀；仅在实际出错时构造前缀，保证合法路径零分配。
func (s *SiteItem) appendValidationErrors(errs ValidationErrors, itemIndex int) ValidationErrors {
	prefix := ""
	add := func(msg string) {
		if itemIndex > 0 && prefix == "" {
			prefix = "第" + strconv.Itoa(itemIndex) + "条数据验证失败: "
		}
		errs = append(errs, prefix+msg)
	}

	if s == nil {
		add(errItemNil)
		return errs
	}

	if strings.TrimSpace(s.SiteName) == "" {
		add(errSiteNameEmpty)
	}

	if s.SiteID == "" {
		add(errSiteIDEmpty)
	} else if _, err := strconv.ParseInt(s.SiteID, 10, 64); err != nil {
		add(errSiteIDInvalid + ": " + s.SiteID)
	}

	if s.Duplication != "" {
		duplication := strings.TrimSpace(strings.TrimSuffix(strings.TrimSpace(s.Duplication), "%"))
		v, err := strconv.ParseFloat(duplication, 64)
		if err != nil || math.IsNaN(v) || math.IsInf(v, 0) {
			add(errDuplicationInvalid + ": " + s.Duplication)
		}
	}

	if s.Size != "" && !isValidSize(s.Size) {
		add(errSizeInvalid + ": " + s.Size)
	}

	if s.ID <= 0 {
		add(errIDInvalid + ": " + strconv.Itoa(s.ID))
	}

	return errs
}

// ProcessedData 完整的Top1000数据
type ProcessedData struct {
	Time  string     `json:"time"`
	Items []SiteItem `json:"items"`
}

// Validate 验证完整数据，收集所有验证错误。
func (p *ProcessedData) Validate() error {
	if p == nil {
		return ValidationErrors{errDataNil}
	}

	var errs ValidationErrors

	if strings.TrimSpace(p.Time) == "" {
		errs = append(errs, errTimeEmpty)
	}

	if len(p.Items) == 0 {
		errs = append(errs, errItemsEmpty)
	}

	for i := range p.Items {
		errs = p.Items[i].appendValidationErrors(errs, i+1)
	}

	if len(errs) > 0 {
		return errs
	}
	return nil
}
