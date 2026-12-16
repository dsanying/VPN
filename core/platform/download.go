package platform

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"net/url"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"time"
)

// DownloadResponse 是一跳 HTTP 响应。宿主传输不得自动跟随重定向；
// 是否接受跳转由本层按 https/凭据/次数硬校验后决定。
type DownloadResponse struct {
	Status  int
	Headers map[string]string
	Body    io.ReadCloser
}

// DownloadTransport 是宿主网络执行边界。实现必须在 ctx 取消时关闭在途读取。
type DownloadTransport interface {
	Get(ctx context.Context, rawURL string) (*DownloadResponse, error)
}

type DownloadKind int

const (
	AppDownload DownloadKind = iota
	CoreDownload
)

type VerifiedDownloadRequest struct {
	Kind             DownloadKind
	URL              string
	Destination      string // App 必填；Core 忽略并在 TempDir 内按资产后缀生成随机临时名
	ExpectedSize     int64  // App 可传 GitHub asset size；Core 只信 Content-Length
	ExpectedSHA256   string // 只允许来自官方发布者元数据；镜像不得提供或覆盖它
	UserMirrorPrefix string
	TempDir          string // Core 必填
	Platform         string // win32/darwin/linux，用于 Core 临时文件后缀
	OnMirror         func()
	OnProgress       func(downloaded, total int64)
	VerifiedStore    *VerifiedDownloadStore // App 安装证据链；成功时写入 path→digest
}

type VerifiedDownloadResult struct {
	Path   string
	SHA256 string
	Bytes  int64
}

var bareSHA256Re = regexp.MustCompile(`^[a-f0-9]{64}$`)

// DownloadVerified 执行「候选镜像链 + 同一官方 digest」下载。镜像我方只传输字节：
// 每一次重试都沿用最初官方摘要，失败/取消先关句柄并删除半成品，再进入下一候选。
func DownloadVerified(ctx context.Context, transport DownloadTransport, req VerifiedDownloadRequest) (*VerifiedDownloadResult, error) {
	if err := validateDownloadRequest(req); err != nil {
		return nil, err
	}
	if req.Kind == AppDownload && req.VerifiedStore != nil {
		req.VerifiedStore.Delete(req.Destination)
	}
	candidates, err := GithubDownloadCandidates(req.URL, req.UserMirrorPrefix)
	if err != nil {
		if req.Kind == CoreDownload {
			return nil, errors.New("内核下载必须使用无凭据的 HTTPS 地址")
		}
		return nil, errors.New("更新下载地址或重定向不安全")
	}
	redirects := 0
	var lastErr error
	for index, candidate := range candidates {
		// App 版递归把 redirects 计数随镜像候选继续传递；Core 版每次 downloadFile 调用重新计数。
		candidateRedirects := &redirects
		if req.Kind == CoreDownload {
			candidateRedirects = new(int)
		}
		result, err := downloadOneCandidate(ctx, transport, req, candidate, candidateRedirects)
		if err == nil {
			return result, nil
		}
		lastErr = err
		if ctx.Err() != nil {
			return nil, lastErr // 用户取消绝不进入镜像重试
		}
		if index+1 < len(candidates) {
			if req.OnMirror != nil {
				req.OnMirror()
			}
			continue
		}
	}
	return nil, lastErr
}

func validateDownloadRequest(req VerifiedDownloadRequest) error {
	if req.ExpectedSHA256 == "" {
		if req.Kind == CoreDownload {
			return errors.New("无法取得内核官方 SHA-256，已中止下载")
		}
		return errors.New("无法取得应用安装包的官方 SHA-256，已中止下载")
	}
	if !bareSHA256Re.MatchString(req.ExpectedSHA256) {
		if req.Kind == CoreDownload {
			return errors.New("无法取得内核官方 SHA-256，已中止下载")
		}
		return errors.New("应用安装包缺少有效的官方 SHA-256")
	}
	u, err := parseCanonicalURL(req.URL)
	if err != nil || u.Scheme != "https" || u.Host == "" || urlHasCredentials(u) {
		if req.Kind == CoreDownload {
			return errors.New("内核下载必须使用无凭据的 HTTPS 地址")
		}
		return errors.New("更新下载地址或重定向不安全")
	}
	return nil
}

func downloadOneCandidate(ctx context.Context, transport DownloadTransport, req VerifiedDownloadRequest, candidate string, redirects *int) (*VerifiedDownloadResult, error) {
	currentURL := candidate
	for {
		if err := ctx.Err(); err != nil {
			return nil, downloadCancelError(req.Kind, err)
		}
		destination, err := downloadDestination(req, currentURL)
		if err != nil {
			return nil, err
		}
		redirect, result, err := downloadOneResponse(ctx, transport, req, currentURL, destination)
		if err != nil {
			return nil, err
		}
		if redirect == "" {
			return result, nil
		}
		invalidRedirect := errors.New("应用下载重定向无效")
		if req.Kind == CoreDownload {
			invalidRedirect = errors.New("内核下载重定向无效")
		}
		next, err := url.Parse(redirect)
		if err != nil {
			return nil, invalidRedirect
		}
		if !next.IsAbs() {
			base, baseErr := url.Parse(currentURL)
			if baseErr != nil {
				return nil, invalidRedirect
			}
			next = base.ResolveReference(next)
		}
		*redirects++
		if next.Scheme != "https" || next.Host == "" || urlHasCredentials(next) || *redirects > 5 {
			if req.Kind == CoreDownload {
				return nil, errors.New("内核下载重定向不安全")
			}
			return nil, errors.New("应用下载重定向不安全")
		}
		currentURL = next.String()
	}
}

func downloadCancelError(kind DownloadKind, cause error) error {
	if kind == AppDownload {
		return errors.New("下载已取消")
	}
	return cause
}

func downloadDestination(req VerifiedDownloadRequest, rawURL string) (string, error) {
	if req.Kind == AppDownload {
		return req.Destination, nil
	}
	if req.TempDir == "" {
		return "", errors.New("missing core temporary directory")
	}
	ext := ".tar.gz"
	if req.Platform == "win32" {
		ext = ".zip"
	}
	if u, err := url.Parse(rawURL); err == nil {
		pathname := u.Path
		urlExt := path.Ext(pathname)
		if urlExt != "" {
			if strings.HasSuffix(pathname, ".tar.gz") {
				ext = ".tar.gz"
			} else {
				ext = urlExt
			}
		}
	}
	if req.Platform == "win32" && ext != ".zip" {
		ext = ".zip"
	}
	randomPart := make([]byte, 4)
	if _, err := rand.Read(randomPart); err != nil {
		return "", err
	}
	return filepath.Join(req.TempDir, fmt.Sprintf("sing-box-core-update-%d-%s%s", time.Now().UnixMilli(), hex.EncodeToString(randomPart), ext)), nil
}

// downloadOneResponse 下载一个响应。返回 redirect 非空表示调用方需按同一候选继续跟随。
func downloadOneResponse(ctx context.Context, transport DownloadTransport, req VerifiedDownloadRequest, rawURL, destination string) (redirect string, result *VerifiedDownloadResult, err error) {
	file, err := os.Create(destination)
	if err != nil {
		return "", nil, err
	}
	cleanup := func() {
		_ = file.Close()
		_ = os.Remove(destination)
	}
	response, err := transport.Get(ctx, rawURL)
	if err != nil {
		cleanup()
		return "", nil, err
	}
	if response == nil {
		cleanup()
		return "", nil, errors.New("download transport returned no response")
	}
	if response.Body != nil {
		defer response.Body.Close()
	}
	if response.Status == 301 || response.Status == 302 {
		location := headerValue(response.Headers, "location")
		cleanup()
		if location != "" {
			return location, nil, nil
		}
	}
	if response.Status != 200 {
		cleanup()
		if req.Kind == CoreDownload {
			return "", nil, fmt.Errorf("Download failed: %d", response.Status)
		}
		return "", nil, fmt.Errorf("下载失败: HTTP %d", response.Status)
	}
	if response.Body == nil {
		cleanup()
		return "", nil, errors.New("download transport returned no body")
	}

	expectedBytes := parseExpectedBytes(headerValue(response.Headers, "content-length"), req.ExpectedSize, req.Kind == AppDownload)
	hash := sha256.New()
	buffer := make([]byte, 32*1024)
	var downloaded int64
	for {
		if ctx.Err() != nil {
			cleanup()
			return "", nil, downloadCancelError(req.Kind, ctx.Err())
		}
		n, readErr := response.Body.Read(buffer)
		if n > 0 {
			chunk := buffer[:n]
			if _, err := file.Write(chunk); err != nil {
				cleanup()
				return "", nil, err
			}
			_, _ = hash.Write(chunk)
			downloaded += int64(n)
			if req.OnProgress != nil {
				req.OnProgress(downloaded, req.ExpectedSize)
			}
		}
		if readErr == io.EOF {
			break
		}
		if readErr != nil {
			cleanup()
			return "", nil, readErr
		}
	}
	if err := file.Close(); err != nil {
		_ = os.Remove(destination)
		return "", nil, err
	}
	if expectedBytes >= 0 && downloaded != expectedBytes {
		_ = os.Remove(destination)
		return "", nil, fmt.Errorf("下载不完整：收到 %d 字节，期望 %d（可能被截断）", downloaded, expectedBytes)
	}
	actual := hex.EncodeToString(hash.Sum(nil))
	if actual != req.ExpectedSHA256 {
		_ = os.Remove(destination)
		if req.Kind == CoreDownload {
			return "", nil, fmt.Errorf("内核完整性校验失败：sha256 期望 %s，实得 %s（下载被篡改或镜像返回了不同的文件）", req.ExpectedSHA256, actual)
		}
		return "", nil, errors.New("应用安装包 SHA-256 校验失败，拒绝安装")
	}
	if req.VerifiedStore != nil {
		req.VerifiedStore.Mark(destination, actual)
	}
	return "", &VerifiedDownloadResult{Path: destination, SHA256: actual, Bytes: downloaded}, nil
}

// VerifiedDownloadStore 是「下载时已验证 → 安装前再验证」的会话内证据链。
// digest 只能由 DownloadVerified/官方元数据链写入，绝不接受渲染端或本地状态传入。
type VerifiedDownloadStore struct {
	mu      sync.Mutex
	digests map[string]string
}

func NewVerifiedDownloadStore() *VerifiedDownloadStore {
	return &VerifiedDownloadStore{digests: map[string]string{}}
}

func (s *VerifiedDownloadStore) Mark(path, digest string) {
	if !bareSHA256Re.MatchString(digest) {
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	s.digests[path] = digest
}

func (s *VerifiedDownloadStore) Delete(path string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	delete(s.digests, path)
}

// Verify 安装前按同一下载 digest 重读字节。缺证据/文件变化均 fail-closed；
// 错误文案与桌面版 installVerifiedUpdate 同文。
func (s *VerifiedDownloadStore) Verify(path string) error {
	s.mu.Lock()
	expected := s.digests[path]
	s.mu.Unlock()
	if expected == "" {
		return errors.New("安装包未经官方 SHA-256 校验，拒绝安装")
	}
	file, err := os.Open(path)
	if err != nil {
		return err
	}
	defer file.Close()
	hash := sha256.New()
	if _, err := io.Copy(hash, file); err != nil {
		return err
	}
	if hex.EncodeToString(hash.Sum(nil)) != expected {
		return errors.New("安装包已变化，SHA-256 校验失败")
	}
	return nil
}

func headerValue(headers map[string]string, name string) string {
	for key, value := range headers {
		if strings.EqualFold(key, name) {
			return value
		}
	}
	return ""
}

// parseExpectedBytes：parseInt 前缀解析；缺失/非法按类型回落，Core 无回落时 -1 表示不校验长度。
func parseExpectedBytes(header string, fallback int64, useFallback bool) int64 {
	header = strings.TrimSpace(header)
	if header != "" {
		i := 0
		if i < len(header) && (header[i] == '+' || header[i] == '-') {
			i++
		}
		startDigits := i
		for i < len(header) && header[i] >= '0' && header[i] <= '9' {
			i++
		}
		if i > startDigits {
			var n int64
			_, _ = fmt.Sscanf(header[:i], "%d", &n)
			return n
		}
	}
	if useFallback && fallback > 0 {
		return fallback
	}
	return -1
}
