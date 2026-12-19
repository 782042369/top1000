package model

// 验证错误常量
const (
	errDataNil            = "数据不能为空"
	errItemNil            = "数据条目不能为nil"
	errSiteNameEmpty      = "站点名称不能为空"
	errSiteIDEmpty        = "站点ID不能为空"
	errSiteIDInvalid      = "站点ID必须是数字"
	errDuplicationInvalid = "重复度必须为数字"
	errSizeInvalid        = "文件大小格式错误"
	errIDInvalid          = "ID必须大于0"
	errTimeEmpty          = "时间不能为空"
	errItemsEmpty         = "数据条目不能为空"
)

// isValidSize 零分配校验文件大小格式，等价于正则 ^\d+(\.\d+)?\s*(KB|MB|GB|TB)$。
func isValidSize(s string) bool {
	if len(s) < 3 {
		return false
	}

	switch s[len(s)-2:] {
	case "KB", "MB", "GB", "TB":
	default:
		return false
	}

	// 跳过单位前可选的空白字符（与 Go regexp \s 集合一致）
	end := len(s) - 2
	for end > 0 {
		switch s[end-1] {
		case ' ', '\t', '\n', '\f', '\r':
			end--
		default:
			goto parseNumber
		}
	}

parseNumber:
	if end == 0 {
		return false
	}

	i := 0
	for i < end && s[i] >= '0' && s[i] <= '9' {
		i++
	}
	if i == 0 {
		return false
	}
	if i == end {
		return true
	}
	if s[i] != '.' {
		return false
	}
	i++
	fracStart := i
	for i < end && s[i] >= '0' && s[i] <= '9' {
		i++
	}
	return i > fracStart && i == end
}
