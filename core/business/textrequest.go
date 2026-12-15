package business

import (
	"context"
	"crypto/rand"
	"errors"
	"fmt"
	"net/url"
)

// randomUUID：crypto.randomUUID() 等价（RFC4122 v4 文本）。
func randomUUID() string {
	var b [16]byte
	_, _ = rand.Read(b[:])
	b[6] = (b[6] & 0x0f) | 0x40
	b[8] = (b[8] & 0x3f) | 0x80
	return fmt.Sprintf("%x-%x-%x-%x-%x", b[0:4], b[4:6], b[6:8], b[8:10], b[10:16])
}

// ---- host-text-request.ts + subscription-request.ts 移植 ----

// ErrAborted：TS DOMException('请求已取消','AbortError') 等价。
var ErrAborted = errors.New("请求已取消")

const DefaultSubscriptionUserAgent = "clash.meta"

// HostTextRequester：一次操作一个原生请求身份；取消绝不迟到发布响应。
type HostTextRequester struct {
	host HostTextTransport
}

func NewHostTextRequester(host HostTextTransport) *HostTextRequester {
	return &HostTextRequester{host: host}
}

// Request：HTTPS 且不含用户信息硬门；ctx 取消 → 转发宿主取消原语。
func (r *HostTextRequester) Request(ctx context.Context, rawURL, route, userAgent string, headersOnly bool) (*HostTextResponse, error) {
	parsed, err := url.Parse(rawURL)
	if err != nil || parsed.Scheme != "https" || parsed.User != nil {
		if err == nil {
			// url.Parse 对多数输入宽容；TS new URL 严格。协议/凭据门一致即可。
		}
		return nil, errors.New("请求必须使用不含用户信息的 HTTPS 地址")
	}
	if userAgent == "" {
		userAgent = DefaultSubscriptionUserAgent
	}
	if err := ctx.Err(); err != nil {
		return nil, ErrAborted
	}
	id := randomUUID()
	// ctx 取消 → 宿主取消原语（fire-and-forget，同 TS）。
	done := make(chan struct{})
	go func() {
		select {
		case <-ctx.Done():
			_ = r.host.CancelRequest(context.Background(), id)
		case <-done:
		}
	}()
	defer close(done)
	response, err := r.host.RequestText(ctx, TextRequestOptions{
		ID:          id,
		URL:         rawURL,
		Route:       route,
		UserAgent:   userAgent,
		HeadersOnly: headersOnly,
	})
	if ctx.Err() != nil {
		return nil, ErrAborted
	}
	if err != nil {
		return nil, err
	}
	return response, nil
}

// IsRetryableHostTextError：TLS/格式错误与用户取消绝不静默换网络路径。
func IsRetryableHostTextError(err error) bool {
	switch HostErrorCode(err) {
	case "HTTP_REQUEST_FAILED", "HTTP_TIMEOUT", "HTTP_ROUTE_UNAVAILABLE":
		return true
	}
	return false
}

// RequestSubscription：至多一次直连尝试 + 一次代理尝试；校验失败绝不换路径。
// route: 'auto' 自动（先直连，可重试失败且代理可用时转代理）、'direct'/'proxy' 固定路径。
func RequestSubscription[T any](
	route string,
	proxyAvailable func() bool,
	request func(proxy bool) (T, error),
	retryable func(error) bool,
) (T, error) {
	if route != "auto" {
		return request(route == "proxy" || route == "current")
	}
	result, err := request(false)
	if err != nil {
		if !proxyAvailable() || !retryable(err) {
			var zero T
			return zero, err
		}
		return request(true)
	}
	return result, nil
}
