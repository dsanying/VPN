package business

import (
	"regexp"
	"sort"
	"strings"
)

// ---- subscription-preview.ts 分类器 + subscription-protocol.ts 移植 ----

type SubscriptionErrorKind = string

const (
	ErrKindDNS      SubscriptionErrorKind = "dns"
	ErrKindTimeout  SubscriptionErrorKind = "timeout"
	ErrKindRefused  SubscriptionErrorKind = "refused"
	ErrKindHTTP     SubscriptionErrorKind = "http"
	ErrKindSSRF     SubscriptionErrorKind = "ssrf"
	ErrKindScheme   SubscriptionErrorKind = "scheme"
	ErrKindTooLarge SubscriptionErrorKind = "toolarge"
	ErrKindParse    SubscriptionErrorKind = "parse"
	ErrKindEmpty    SubscriptionErrorKind = "empty"
	ErrKindUnknown  SubscriptionErrorKind = "unknown"
)

// SubscriptionPreviewResult：预检返回形状。
type SubscriptionPreviewResult struct {
	OK         bool                  `json:"ok"`
	NodeCount  int                   `json:"nodeCount,omitempty"`
	Protocols  []ProtocolCount       `json:"protocols,omitempty"`
	ErrorKind  SubscriptionErrorKind `json:"errorKind,omitempty"`
	HTTPStatus int                   `json:"httpStatus,omitempty"`
	Message    string                `json:"message,omitempty"`
}

type ProtocolCount struct {
	Protocol string `json:"protocol"`
	Count    int    `json:"count"`
}

var (
	reTooLarge   = regexp.MustCompile(`体积超过上限|too large|导入内容过大`)
	reScheme     = regexp.MustCompile(`协议不支持|仅允许 http`)
	reEmpty      = regexp.MustCompile(`0 个可用节点|得到 0 个|为空`)
	reSSRFLower  = regexp.MustCompile(`内网|本机|私有地址|ssrf|loopback|private|重定向次数超过`)
	reSSRF       = regexp.MustCompile(`内网|本机`)
	reDNSLower   = regexp.MustCompile(`err_name_not_resolved|getaddrinfo|dns`)
	reTimeoutLow = regexp.MustCompile(`err_timed_out|timeout|timed out|aborted|the operation was aborted`)
	reRefusedLow = regexp.MustCompile(`err_connection_refused|connection refused|econnrefused`)
	reResetLow   = regexp.MustCompile(`err_connection_reset|err_connection_closed|err_address_unreachable|unreachable`)
	reParseLower = regexp.MustCompile(`解析失败|无法识别|结构异常|格式错误|不是有效|parse|yaml|json`)
	reParse      = regexp.MustCompile(`解析|识别|格式`)
)

// ClassifySubscriptionError：错误信号 → errorKind 纯映射（先确定性强信号，后文案关键字）。
func ClassifySubscriptionError(message, code string, httpStatus int) (SubscriptionErrorKind, int) {
	if httpStatus >= 400 {
		return ErrKindHTTP, httpStatus
	}
	upperCode := strings.ToUpper(code)
	lowerMsg := strings.ToLower(message)

	if reTooLarge.MatchString(message) {
		return ErrKindTooLarge, 0
	}
	if reScheme.MatchString(message) {
		return ErrKindScheme, 0
	}
	if reEmpty.MatchString(message) {
		return ErrKindEmpty, 0
	}
	if reSSRFLower.MatchString(lowerMsg) || reSSRF.MatchString(message) {
		return ErrKindSSRF, 0
	}

	switch upperCode {
	case "ENOTFOUND", "EAI_AGAIN":
		return ErrKindDNS, 0
	case "ETIMEDOUT", "UND_ERR_CONNECT_TIMEOUT", "ABORT_ERR":
		return ErrKindTimeout, 0
	case "ECONNREFUSED", "ECONNRESET", "EHOSTUNREACH", "ENETUNREACH":
		return ErrKindRefused, 0
	}

	if reDNSLower.MatchString(lowerMsg) {
		return ErrKindDNS, 0
	}
	if reTimeoutLow.MatchString(lowerMsg) {
		return ErrKindTimeout, 0
	}
	if reRefusedLow.MatchString(lowerMsg) {
		return ErrKindRefused, 0
	}
	if reResetLow.MatchString(lowerMsg) {
		return ErrKindRefused, 0
	}
	if reParseLower.MatchString(lowerMsg) || reParse.MatchString(message) {
		return ErrKindParse, 0
	}
	return ErrKindUnknown, 0
}

// SummarizeNodeProtocols：协议计数（localeCompare 排序；Go 字节序对 ASCII 协议名等价）。
func SummarizeNodeProtocols(servers []map[string]any) []ProtocolCount {
	counts := map[string]int{}
	order := []string{}
	for _, server := range servers {
		protocol := asStr(server["protocol"])
		if _, seen := counts[protocol]; !seen {
			order = append(order, protocol)
		}
		counts[protocol]++
	}
	sort.Strings(order)
	out := make([]ProtocolCount, 0, len(order))
	for _, protocol := range order {
		out = append(out, ProtocolCount{Protocol: protocol, Count: counts[protocol]})
	}
	return out
}
