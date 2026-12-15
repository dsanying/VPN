package business

import (
	"math"
	"regexp"
	"strconv"
	"strings"
	"time"
)

// ---- subscription-usage.ts 移植：标准用量头 + 通知文本 + 结构化信封的用量归一 ----

// Usage：subscription.userInfo 的 map 形态（upload/download/total/used/remaining/expire/balance/currency）。
type Usage = map[string]any

var userInfoPartRe = regexp.MustCompile(`^\s*(upload|download|total|expire)\s*=\s*(\d+(?:\.\d+)?)\s*$`)
var nonnegativeRe = regexp.MustCompile(`^\d+(?:\.\d+)?$`)
var bytesRe = regexp.MustCompile(`(?i)^\s*(\d+(?:\.\d+)?)\s*(B|[KMGT]i?B)\s*$`)

func nonnegative(value any) (float64, bool) {
	switch v := value.(type) {
	case float64:
		if !math.IsInf(v, 0) && !math.IsNaN(v) && v >= 0 {
			return v, true
		}
		return 0, false
	case string:
		if !nonnegativeRe.MatchString(strings.TrimSpace(v)) {
			return 0, false
		}
		n, err := strconv.ParseFloat(strings.TrimSpace(v), 64)
		if err != nil || math.IsInf(n, 0) || n < 0 {
			return 0, false
		}
		return n, true
	}
	return 0, false
}

// ParseSubscriptionUserInfo：subscription-userinfo 响应头 → Usage（空 → nil）。
func ParseSubscriptionUserInfo(header string) Usage {
	result := Usage{}
	for _, part := range strings.Split(header, ";") {
		match := userInfoPartRe.FindStringSubmatch(strings.ToLower(part))
		// 注意：TS 正则带 i 标志但键名用小写化后的 match[1]——直接对原文匹配再 lowercase 键。
		if match == nil {
			continue
		}
		if value, ok := nonnegative(match[2]); ok {
			result[strings.ToLower(match[1])] = value
		}
	}
	if len(result) == 0 {
		return nil
	}
	return result
}

// parseBytes：'10 GB' / '512MiB' 形态 → 字节数；SI 十进制、IEC 二进制。
func parseBytes(value string) (float64, bool) {
	match := bytesRe.FindStringSubmatch(value)
	if match == nil {
		return 0, false
	}
	unit := match[2]
	power := 0
	switch strings.ToUpper(unit[:1]) {
	case "B":
		power = 0
	case "K":
		power = 1
	case "M":
		power = 2
	case "G":
		power = 3
	case "T":
		power = 4
	}
	base := float64(1000)
	if strings.ContainsAny(unit, "iI") {
		base = 1024
	}
	n, err := strconv.ParseFloat(match[1], 64)
	if err != nil {
		return 0, false
	}
	number := n * math.Pow(base, float64(power))
	if math.IsInf(number, 0) || math.IsNaN(number) {
		return 0, false
	}
	return number, true
}

var noticeLabelRe = regexp.MustCompile(`(?i)^\s*(剩余流量|剩餘流量|已用流量|已使用流量|总流量|總流量|流量总额|traffic remaining|remaining traffic|used traffic|total traffic|套餐到期|订阅到期|訂閱到期|到期时间|到期時間|expires?|expiry|账户余额|帳戶餘額|余额|餘額|balance)\s*[:：]\s*(.+?)\s*$`)
var noticeDateRe = regexp.MustCompile(`^(\d{4})[-/](\d{2})[-/](\d{2})$`)
var noticeMoneyRe = regexp.MustCompile(`(?i)^(?:(CNY|USD|EUR|HKD|JPY)\s*|([¥￥$€])\s*)?(\d+(?:\.\d+)?)\s*(元|CNY|USD|EUR|HKD|JPY)?$`)
var expireLabelRe = regexp.MustCompile(`(?i)到期|expire|expiry`)
var balanceLabelRe = regexp.MustCompile(`(?i)余额|餘額|balance`)
var remainingLabelRe = regexp.MustCompile(`(?i)剩|remaining`)
var usedLabelRe = regexp.MustCompile(`(?i)已|used`)

// ParseSubscriptionUsage：标准头 + 节点名通知 + 结构化文档 → 归一化 Usage。
func ParseSubscriptionUsage(header Usage, notices []string, structured any) Usage {
	body := Usage{}
	// 仅显式账户元数据容器；节点字段绝不解释为额度。
	if root, ok := asMap(structured); ok {
		for key, item := range root {
			normalized := strings.ToLower(strings.NewReplacer("-", "", "_", "").Replace(key))
			if normalized != "userinfo" && normalized != "usage" && normalized != "traffic" && normalized != "subscription" {
				continue
			}
			container, ok := asMap(item)
			if !ok {
				continue
			}
			for fieldName, rawValue := range container {
				field := strings.ToLower(fieldName)
				switch field {
				case "upload", "download", "total", "used", "remaining":
					value, ok := nonnegative(rawValue)
					if !ok {
						if s, isStr := rawValue.(string); isStr {
							value, ok = parseBytes(s)
						}
					}
					if ok {
						body[field] = value
					}
				case "expire", "balance":
					if value, ok := nonnegative(rawValue); ok {
						body[field] = value
					}
				case "currency":
					if s, isStr := rawValue.(string); isStr && len(s) == 3 {
						alpha := true
						for _, r := range s {
							if !(r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z') {
								alpha = false
							}
						}
						if alpha {
							body["currency"] = strings.ToUpper(s)
						}
					}
				}
			}
		}
	}
	for _, name := range notices {
		match := noticeLabelRe.FindStringSubmatch(name)
		if match == nil {
			continue
		}
		label, value := match[1], match[2]
		if expireLabelRe.MatchString(label) {
			// 纯日期到期 = 设备时区当日零点，绝不推断 UTC 日期。
			if date := noticeDateRe.FindStringSubmatch(value); date != nil {
				y, _ := strconv.Atoi(date[1])
				mo, _ := strconv.Atoi(date[2])
				d, _ := strconv.Atoi(date[3])
				t := time.Date(y, time.Month(mo), d, 0, 0, 0, 0, time.Local)
				if t.Year() == y && int(t.Month()) == mo && t.Day() == d {
					body["expire"] = float64(t.UnixMilli()) / 1000
				}
			} else if epoch, ok := nonnegative(value); ok && epoch >= 1e9 && epoch < 1e11 {
				body["expire"] = epoch
			}
		} else if balanceLabelRe.MatchString(label) {
			if money := noticeMoneyRe.FindStringSubmatch(value); money != nil {
				if amount, ok := nonnegative(money[3]); ok {
					body["balance"] = amount
					currency := money[1]
					if currency == "" {
						if money[4] == "元" {
							currency = "CNY"
						} else {
							currency = money[4]
						}
					}
					if currency == "" {
						currency = money[2]
					}
					if currency != "" {
						if currency == "¥" || currency == "￥" {
							// TS 原文照搬符号本身（无 CNY 映射）——下游 currency 校验会拒绝非 3 字母。
							body["currency"] = strings.ToUpper(currency)
						} else {
							body["currency"] = strings.ToUpper(currency)
						}
					}
				}
			}
		} else {
			if amount, ok := parseBytes(value); ok {
				field := "total"
				if remainingLabelRe.MatchString(label) {
					field = "remaining"
				} else if usedLabelRe.MatchString(label) {
					field = "used"
				}
				body[field] = amount
			}
		}
	}
	// header 覆盖 body（{...body, ...header}）。
	for k, v := range header {
		body[k] = v
	}
	return NormalizeSubscriptionUsage(body)
}

// NormalizeSubscriptionUsage：调和已知量，绝不发明零或无限额度。
func NormalizeSubscriptionUsage(info Usage) Usage {
	if info == nil {
		return nil
	}
	result := Usage{}
	for _, field := range []string{"upload", "download", "total", "used", "remaining", "expire", "balance"} {
		if value, ok := nonnegative(info[field]); ok {
			result[field] = value
		}
	}
	if currency, ok := info["currency"]; ok {
		result["currency"] = currency
	}
	upload, hasUpload := result["upload"].(float64)
	download, hasDownload := result["download"].(float64)
	if hasUpload && hasDownload {
		used := upload + download
		if !math.IsInf(used, 0) && !math.IsNaN(used) {
			result["used"] = used
		} else {
			delete(result, "used")
			delete(result, "remaining")
		}
	}
	total, hasTotal := result["total"].(float64)
	used, hasUsed := result["used"].(float64)
	remaining, hasRemaining := result["remaining"].(float64)
	if !hasTotal && hasUsed && hasRemaining {
		t := used + remaining
		if !math.IsInf(t, 0) && !math.IsNaN(t) {
			result["total"] = t
			total, hasTotal = t, true
		}
	}
	if hasTotal && hasUsed {
		result["remaining"] = math.Max(0, total-used)
	} else if hasTotal && hasRemaining && remaining <= total {
		result["used"] = total - remaining
	}
	if len(result) == 0 {
		return nil
	}
	return result
}
