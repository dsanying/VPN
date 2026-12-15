package business

import (
	"encoding/json"
	"fmt"
	"regexp"
	"strings"
)

// ---- subscription-sync-error.ts 移植：上次同步失败的持久化诊断 ----

const maxSyncMessageChars = 500
const maxBodyPreviewChars = 240
const bodyPreviewSampleChars = 4096

var redactURLRe = regexp.MustCompile(`\S*://\S*`)
var redactTokenRe = regexp.MustCompile(`[A-Za-z0-9+/_-]{32,}`)
var whitespaceRe = regexp.MustCompile(`\s+`)

// redactText：URL（常含 token/节点凭据）整体打码 + 长 base64/hex 令牌打码。
func redactText(text string) string {
	text = redactURLRe.ReplaceAllString(text, "<redacted-url>")
	return redactTokenRe.ReplaceAllString(text, "<redacted>")
}

// truncateRunes：按字符数截断（TS [...text] 码点语义）。
func truncateRunes(text string, max int) string {
	runes := []rune(text)
	if len(runes) <= max {
		return text
	}
	return string(runes[:max]) + "…"
}

func sampleRunes(text string, max int) string {
	runes := []rune(text)
	if len(runes) <= max {
		return text
	}
	return string(runes[:max])
}

// SanitizeBodyPreview：压缩空白、URL/长令牌打码、截断到 240 字符。
func SanitizeBodyPreview(content string) string {
	flat := strings.TrimSpace(whitespaceRe.ReplaceAllString(sampleRunes(content, bodyPreviewSampleChars), " "))
	return truncateRunes(redactText(flat), maxBodyPreviewChars)
}

// PreviewCarrier：bodyPreview/upstreamMessage 的携带接口（解析错误上下文）。
type PreviewCarrier struct {
	BodyPreview     string
	UpstreamMessage string
}

// AttachBodyPreview：首个写入者胜出（嵌套 provider 失败保留最内层预览）。
func AttachBodyPreview(carrier *PreviewCarrier, content string) {
	if carrier != nil && carrier.BodyPreview == "" {
		carrier.BodyPreview = SanitizeBodyPreview(content)
	}
}

var upstreamTitleRe = regexp.MustCompile(`(?i)<title>([^<]{1,200})</title>`)

// AttachUpstreamMessage：行业通用键名白名单（message/msg/error）+ HTML <title>。
func AttachUpstreamMessage(carrier *PreviewCarrier, content string) {
	if carrier == nil || carrier.UpstreamMessage != "" {
		return
	}
	flat := strings.TrimSpace(sampleRunes(content, bodyPreviewSampleChars))
	found := ""
	if strings.HasPrefix(flat, "{") {
		var obj map[string]any
		if err := json.Unmarshal([]byte(flat), &obj); err == nil {
			for _, key := range []string{"message", "msg", "error"} {
				if value, ok := obj[key].(string); ok && strings.TrimSpace(value) != "" {
					found = strings.TrimSpace(value)
					break
				}
			}
		}
	}
	if found == "" {
		if title := upstreamTitleRe.FindStringSubmatch(flat); title != nil {
			found = strings.TrimSpace(title[1])
		}
	}
	if found != "" {
		carrier.UpstreamMessage = truncateRunes(redactText(found), 200)
	}
}

// BuildLastSyncError：任意错误 → 持久化诊断记录；空字段一律省略。
// httpStatus/contentType/bodyPreview/upstreamMessage 由错误链携带（DiagOf）。
func BuildLastSyncError(err error, at string) map[string]any {
	message := ""
	if err != nil {
		message = err.Error()
	}
	if message == "" {
		message = fmt.Sprintf("%v", err)
	}
	if message == "" || message == "<nil>" {
		message = "unknown error"
	}
	diag := DiagOf(err)
	out := map[string]any{
		"at":      at,
		"message": truncateRunes(redactText(message), maxSyncMessageChars),
	}
	if diag.HTTPStatus != 0 {
		out["httpStatus"] = float64(diag.HTTPStatus)
	}
	if diag.ContentType != "" {
		out["contentType"] = diag.ContentType
	}
	if diag.BodyPreview != "" {
		out["bodyPreview"] = diag.BodyPreview
	}
	if diag.UpstreamMessage != "" {
		out["upstreamMessage"] = diag.UpstreamMessage
	}
	return out
}
