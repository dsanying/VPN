package business

import (
	"encoding/json"
	"errors"
	"strings"
	"time"
)

func nowMillis() int64 {
	return time.Now().UnixMilli()
}

// ---- subscription-upstream-empty.ts 移植：上游未下发节点的分层判定 ----
//
// 决策层只依赖两类跨供应商标准信号：
//  ① 解析器的结构化结论（所有格式解析完仍 0 节点这一事实）；
//  ② subscription-userinfo 响应头推断最可能原因。
// 供应商自己的报错文案经脱敏预览呈现，永不参与分支判定。

// FailureDiagnostics：错误上携带的失败诊断字段（httpStatus/contentType/bodyPreview/upstreamMessage）。
// 业务层包装解析/拉取错误时填充；持久化 lastSyncError 时读取。
type FailureDiagnostics struct {
	HTTPStatus      int
	ContentType     string
	BodyPreview     string
	UpstreamMessage string
}

// DiagError：携带诊断字段的错误（包装链透明）。
type DiagError struct {
	Message string
	Diag    FailureDiagnostics
	Cause   error
}

func (e *DiagError) Error() string { return e.Message }
func (e *DiagError) Unwrap() error { return e.Cause }

// DiagFields：错误链诊断携带接口。
type diagCarrier interface {
	DiagFields() FailureDiagnostics
}

// DiagFields：DiagError 携带者实现。
func (e *DiagError) DiagFields() FailureDiagnostics { return e.Diag }

// DiagFields：UpstreamEmptyError 携带者实现（enrich 时自 cause 复制）。
func (e *UpstreamEmptyError) DiagFields() FailureDiagnostics { return e.Diag }

// DiagOf：提取错误链上的诊断字段（首个携带者胜出，同 TS「首个写入者胜出」）。
func DiagOf(err error) FailureDiagnostics {
	var carrier diagCarrier
	if errors.As(err, &carrier) {
		return carrier.DiagFields()
	}
	return FailureDiagnostics{}
}

// IsEmptySubscriptionContent：解析器结构化「空内容」结论判定。
// core/subscription 的 contentError 与 TS EmptySubscriptionContentError 同文——
// 四个 throw 点的文案（黄金语料互锁）：三个含「解析得到 0 个可用节点」，一个前缀「无法识别订阅格式」。
func IsEmptySubscriptionContent(err error) bool {
	if err == nil {
		return false
	}
	msg := err.Error()
	return strings.Contains(msg, "解析得到 0 个可用节点") || strings.HasPrefix(msg, "无法识别订阅格式")
}

// UpstreamEmptyReason：quota-exhausted | expired | suspended。
type UpstreamEmptyReason string

const (
	ReasonQuotaExhausted UpstreamEmptyReason = "quota-exhausted"
	ReasonExpired        UpstreamEmptyReason = "expired"
	ReasonSuspended      UpstreamEmptyReason = "suspended"
)

// UpstreamEmptyError：语义化上游空响应错误（reason + 面向用户的恢复路径文案）。
type UpstreamEmptyError struct {
	Reason  UpstreamEmptyReason
	Message string
	Diag    FailureDiagnostics
	Cause   error
}

func (e *UpstreamEmptyError) Error() string { return e.Message }
func (e *UpstreamEmptyError) Unwrap() error { return e.Cause }

// UpstreamEmptyReasonOf：用量（标准头字段）→ 最可能原因的纯推断；都不满足归账户状态异常。
func UpstreamEmptyReasonOf(usage Usage) UpstreamEmptyReason {
	if usage != nil {
		used, hasUsed := usage["used"].(float64)
		if !hasUsed {
			upload, hasUpload := usage["upload"].(float64)
			download, hasDownload := usage["download"].(float64)
			if hasUpload && hasDownload {
				used, hasUsed = upload+download, true
			}
		}
		if total, ok := usage["total"].(float64); ok && total > 0 && hasUsed && used >= total {
			return ReasonQuotaExhausted
		}
		if expire, ok := usage["expire"].(float64); ok && expire > 0 && expire*1000 < float64(nowMillis()) {
			return ReasonExpired
		}
	}
	return ReasonSuspended
}

func upstreamEmptyMessage(reason UpstreamEmptyReason) string {
	switch reason {
	case ReasonQuotaExhausted:
		return "上游未下发任何节点：套餐流量已用尽，续费或等待流量重置后同步即可恢复"
	case ReasonExpired:
		return "上游未下发任何节点：订阅已过期，续费后同步即可恢复"
	default:
		return "上游未下发任何节点：请确认套餐状态（流量、有效期、账户是否正常）"
	}
}

// EnrichUpstreamEmpty：结构化空内容 + 标准用量头 → 语义化原因。
// 非空内容错误原样返回；suspended 保留原文并追加指引。
func EnrichUpstreamEmpty(err error, usage Usage) error {
	if err == nil || !IsEmptySubscriptionContent(err) {
		return err
	}
	reason := UpstreamEmptyReasonOf(usage)
	message := upstreamEmptyMessage(reason)
	if reason == ReasonSuspended {
		message = err.Error() + "。" + message
	}
	diag := DiagOf(err)
	return &UpstreamEmptyError{Reason: reason, Message: message, Diag: diag, Cause: err}
}

// ---- 包装层解包 ----

var nodeContainerKeys = []string{"outbounds", "proxies", "proxy-providers", "servers", "configs"}
var wrapperKeys = []string{"data", "content", "result"}

func hasNodeContainer(value any) bool {
	m, ok := asMap(value)
	if !ok {
		return false
	}
	for _, key := range nodeContainerKeys {
		if _, present := m[key]; present {
			return true
		}
	}
	return false
}

// UnwrapNestedContainer：顶层 JSON 无节点容器、但 data/content/result 单层下挂节点容器
// → 返回该层 JSON 文本；其余返回空串。只探一层。
func UnwrapNestedContainer(trimmed string) string {
	if len(trimmed) == 0 || len(trimmed) > 64*1024 || !strings.HasPrefix(trimmed, "{") {
		return ""
	}
	var parsed any
	if err := json.Unmarshal([]byte(trimmed), &parsed); err != nil {
		return ""
	}
	root, ok := asMap(parsed)
	if !ok || hasNodeContainer(root) {
		return ""
	}
	for _, key := range wrapperKeys {
		if inner, present := root[key]; present && hasNodeContainer(inner) {
			raw, err := json.Marshal(inner)
			if err == nil {
				return string(raw)
			}
		}
	}
	return ""
}
