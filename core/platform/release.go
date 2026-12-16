package platform

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"time"
)

// ReleaseAsset / PublisherRelease 是官方发布者元数据。镜像我方只用于字节传输，
// digest、资产身份、tag 与 URL 只允许来自 github.com 官方元数据。
type ReleaseAsset struct {
	Name               string  `json:"name"`
	BrowserDownloadURL string  `json:"browser_download_url"`
	Digest             string  `json:"digest,omitempty"`
	Size               float64 `json:"size,omitempty"`
}

type PublisherRelease struct {
	TagName     string         `json:"tag_name"`
	Name        string         `json:"name,omitempty"`
	Prerelease  bool           `json:"prerelease"`
	Draft       bool           `json:"draft"`
	Assets      []ReleaseAsset `json:"assets"`
	Body        string         `json:"body"`
	PublishedAt string         `json:"published_at,omitempty"`
	HTMLURL     string         `json:"html_url"`
}

type ReleaseResponse struct {
	Status int
	Body   string
}

// ReleaseRead 是宿主读取元数据的传输原语。实现应尊重 ctx；即便它不尊重，
// FetchPublisherReleases 也保证单次读取 15s 上限。
type ReleaseRead func(ctx context.Context, rawURL, accept string) (*ReleaseResponse, error)

var releaseRepositories = map[string]bool{"dsanying/VPN": true, "SagerNet/sing-box": true}

const maxReleaseBytes = 16 * 1024 * 1024
const defaultReleaseReadTimeout = 15 * time.Second

var (
	releaseAssetTagRe  = regexp.MustCompile(`^v?\d+\.\d+\.\d+(?:-[a-zA-Z0-9.-]+)?$`)
	releaseTagStrictRe = regexp.MustCompile(`^v?\d+\.\d+\.\d+$`)
	sha256DigestRe     = regexp.MustCompile(`(?i)^sha256:[a-f0-9]{64}$`)
	htmlCommentRe      = regexp.MustCompile(`<!--[\s\S]*?-->`)
	htmlScriptRe       = regexp.MustCompile(`(?i)<script\b[\s\S]*?</script>`)
	htmlLiRe           = regexp.MustCompile(`(?i)<li\b[^>]*>([\s\S]*?)</li>`)
	htmlAnchorRe       = regexp.MustCompile(`(?i)<a\b[^>]*>`)
	htmlClipboardRe    = regexp.MustCompile(`(?i)<clipboard-copy\b[^>]*>`)
	htmlFragmentRe     = regexp.MustCompile(`(?i)<include-fragment\b[^>]*>`)
	htmlNoReleasesRe   = regexp.MustCompile(`(?i)<h2\b[^>]*>\s*There (?:aren’t|aren't|aren&#39;t) any releases here\s*</h2>`)
)

func repositoryGuard(repository string) error {
	if !releaseRepositories[repository] {
		return errors.New("Unsupported release publisher")
	}
	return nil
}

// htmlAttribute 提取双引号或单引号属性并解开桌面版处理的三种实体。
// Go regexp 无后向引用，不能用 JS 的 (["'])(.*?)\1 形态。
func htmlAttribute(tag, name string) string {
	re := regexp.MustCompile(`(?is)\s` + regexp.QuoteMeta(name) + `\s*=\s*(?:"([^"]*)"|'([^']*)')`)
	match := re.FindStringSubmatch(tag)
	if match == nil {
		return ""
	}
	value := match[1]
	if value == "" && match[2] != "" {
		value = match[2]
	}
	value = strings.ReplaceAll(value, "&amp;", "&")
	value = strings.ReplaceAll(value, "&quot;", "\"")
	value = strings.ReplaceAll(value, "&#39;", "'")
	return value
}

func boundedReleaseBody(body string) (string, error) {
	if len([]byte(body)) > maxReleaseBytes {
		return "", errors.New("Release response too large")
	}
	body = htmlCommentRe.ReplaceAllString(body, "")
	body = htmlScriptRe.ReplaceAllString(body, "")
	return body, nil
}

// canonicalizeJavascriptURL 复刻 WHATWG URL 对本链路上关键的规范化：
// host 小写、https 默认 :443 移除、空 userinfo 移除、路径段 dot/encoded-dot 归并；
// 与 JS 一样保留重复斜杠与非 dot 百分号编码原文（大小写也不改写）。
func canonicalizeJavascriptURL(u *url.URL) *url.URL {
	if u == nil {
		return nil
	}
	out := *u
	out.Scheme = strings.ToLower(out.Scheme)
	host := strings.ToLower(out.Hostname())
	if port := out.Port(); port != "" {
		if numeric, convErr := strconv.Atoi(port); convErr == nil {
			if !(out.Scheme == "https" && numeric == 443) {
				host += ":" + strconv.Itoa(numeric)
			}
		} else {
			host += ":" + port
		}
	}
	out.Host = host
	if out.User != nil && out.User.Username() == "" {
		if _, hasPassword := out.User.Password(); !hasPassword {
			out.User = nil
		}
	}

	escaped := out.EscapedPath()
	parts := strings.Split(escaped, "/")
	stack := []string{}
	isEncodedDot := func(segment string) bool {
		lower := strings.ToLower(segment)
		switch lower {
		case ".", "%2e":
			return true
		}
		return false
	}
	isEncodedDotDot := func(segment string) bool {
		lower := strings.ToLower(segment)
		return lower == ".." || lower == ".%2e" || lower == "%2e." || lower == "%2e%2e"
	}
	for i, segment := range parts {
		if i == 0 {
			stack = append(stack, segment)
			continue
		}
		last := i == len(parts)-1
		if isEncodedDotDot(segment) {
			if len(stack) > 1 {
				stack = stack[:len(stack)-1]
			}
			if last {
				stack = append(stack, "")
			}
			continue
		}
		if isEncodedDot(segment) {
			if last {
				stack = append(stack, "")
			}
			continue
		}
		stack = append(stack, segment)
	}
	normalizedEscaped := strings.Join(stack, "/")
	decodedSegments := []string{}
	validRawPath := true
	for _, segment := range strings.Split(normalizedEscaped, "/") {
		decoded, err := url.PathUnescape(segment)
		if err != nil {
			validRawPath = false
			break
		}
		decodedSegments = append(decodedSegments, decoded)
	}
	if validRawPath {
		out.Path = strings.Join(decodedSegments, "/")
		if normalizedEscaped == out.Path {
			out.RawPath = ""
		} else {
			out.RawPath = normalizedEscaped
		}
	} else {
		out.Path = normalizedEscaped
		out.RawPath = ""
	}
	return &out
}

func parseCanonicalURL(raw string) (*url.URL, error) {
	u, err := url.Parse(raw)
	if err != nil {
		return nil, err
	}
	return canonicalizeJavascriptURL(u), nil
}

func urlHasCredentials(u *url.URL) bool {
	if u == nil || u.User == nil {
		return false
	}
	password, _ := u.User.Password()
	return u.User.Username() != "" || password != ""
}

func githubURLOK(u *url.URL) bool {
	if u == nil || u.Scheme != "https" || strings.ToLower(u.Hostname()) != "github.com" {
		return false
	}
	if port := u.Port(); port != "" {
		return false // canonicalize 只移除默认 :443；显式非默认端口不属于 github.com origin
	}
	return !urlHasCredentials(u)
}

func decodedPathSegments(u *url.URL) ([]string, error) {
	escaped := u.EscapedPath()
	segments := []string{}
	for _, seg := range strings.Split(escaped, "/") {
		if seg == "" {
			continue
		}
		decoded, err := url.PathUnescape(seg)
		if err != nil {
			return nil, errors.New("Invalid publisher release asset")
		}
		segments = append(segments, decoded)
	}
	return segments, nil
}

// ValidatePublisherAsset：仓库、host、tag、文件名、路径逐项硬校验。
func ValidatePublisherAsset(repository, tag, name, raw string) error {
	if err := repositoryGuard(repository); err != nil {
		return err
	}
	u, err := parseCanonicalURL(raw)
	if err != nil || u == nil {
		return errors.New("Invalid publisher release asset")
	}
	segments, segErr := decodedPathSegments(u)
	if err != nil || segErr != nil || !githubURLOK(u) || u.RawQuery != "" || u.Fragment != "" ||
		!releaseAssetTagRe.MatchString(tag) || name == "" || strings.ContainsAny(name, `/\`) {
		return errors.New("Invalid publisher release asset")
	}
	expected := repository + "/releases/download/" + tag + "/" + name
	if strings.Join(segments, "/") != expected || len(segments) != 6 {
		return errors.New("Invalid publisher release asset")
	}
	return nil
}

func resolveGithubURL(raw string) (*url.URL, error) {
	u, err := url.Parse(raw)
	if err != nil {
		return nil, err
	}
	if !u.IsAbs() {
		base, _ := url.Parse("https://github.com")
		u = base.ResolveReference(u)
	}
	return canonicalizeJavascriptURL(u), nil
}

// ParsePublisherAssets：HTML expanded_assets 解析；摘要缺失、歧义、重复资产、
// 非官方 host/仓库/tag/文件名全部 fail-closed。
func ParsePublisherAssets(repository, tag, body string) ([]ReleaseAsset, error) {
	if err := repositoryGuard(repository); err != nil {
		return nil, err
	}
	bounded, err := boundedReleaseBody(body)
	if err != nil {
		return nil, err
	}
	assets := []ReleaseAsset{}
	seen := map[string]bool{}
	for _, row := range htmlLiRe.FindAllStringSubmatch(bounded, -1) {
		anchor := ""
		for _, match := range htmlAnchorRe.FindAllString(row[1], -1) {
			if href := htmlAttribute(match, "href"); strings.Contains(href, "/releases/download/") {
				anchor = href
				break
			}
		}
		if anchor == "" {
			continue // 源码归档不是安装资产
		}
		hashes := []string{}
		for _, match := range htmlClipboardRe.FindAllString(row[1], -1) {
			if value := htmlAttribute(match, "value"); value != "" {
				hashes = append(hashes, value)
			}
		}
		digest := ""
		shaCount := 0
		for _, value := range hashes {
			if sha256DigestRe.MatchString(value) {
				digest = value
			}
			if strings.HasPrefix(strings.ToLower(value), "sha256:") {
				shaCount++
			}
		}
		if digest == "" || shaCount != 1 {
			return nil, errors.New("Official release asset has no unambiguous SHA-256")
		}
		u, err := resolveGithubURL(anchor)
		if err != nil {
			return nil, errors.New("Invalid publisher release asset")
		}
		segments, segErr := decodedPathSegments(u)
		if segErr != nil || len(segments) == 0 {
			return nil, errors.New("Invalid publisher release asset")
		}
		name := segments[len(segments)-1]
		if err := ValidatePublisherAsset(repository, tag, name, u.String()); err != nil {
			return nil, err
		}
		if seen[name] {
			return nil, errors.New("Duplicate release asset")
		}
		seen[name] = true
		assets = append(assets, ReleaseAsset{
			Name:               name,
			BrowserDownloadURL: u.String(),
			Digest:             strings.ToLower(digest),
		})
	}
	if len(assets) == 0 {
		return nil, errors.New("Official release page has no verified assets")
	}
	return assets, nil
}

// FetchPublisherReleases：官方 Releases API 为主，失败回退官方 Release 页面。
// 每次元数据读取 15s 有界；即使宿主传输忽略 ctx，也不会让一个无响应 API 阻断 fallback。
func FetchPublisherReleases(ctx context.Context, repository string, read ReleaseRead) ([]PublisherRelease, error) {
	return fetchPublisherReleasesWithDeadline(ctx, repository, read, defaultReleaseReadTimeout)
}

func fetchPublisherReleasesWithDeadline(ctx context.Context, repository string, read ReleaseRead, deadline time.Duration) ([]PublisherRelease, error) {
	if err := repositoryGuard(repository); err != nil {
		return nil, err
	}
	boundedRead := func(rawURL, accept string) (*ReleaseResponse, error) {
		attemptCtx, cancel := context.WithTimeout(ctx, deadline)
		defer cancel()
		type result struct {
			response *ReleaseResponse
			err      error
		}
		ch := make(chan result, 1)
		go func() {
			response, err := read(attemptCtx, rawURL, accept)
			ch <- result{response, err}
		}()
		select {
		case r := <-ch:
			return r.response, r.err
		case <-attemptCtx.Done():
			return nil, errors.New("Release metadata request cancelled or timed out")
		}
	}
	return fetchBoundedPublisherReleases(repository, boundedRead)
}

func jsErrorText(err error) string {
	if err == nil {
		return "null"
	}
	return "Error: " + err.Error()
}

func fetchBoundedPublisherReleases(repository string, read func(rawURL, accept string) (*ReleaseResponse, error)) ([]PublisherRelease, error) {
	var apiError error
	releases, err := func() ([]PublisherRelease, error) {
		response, err := read(
			"https://api.github.com/repos/"+repository+"/releases",
			"application/vnd.github+json",
		)
		if err != nil {
			return nil, err
		}
		if response == nil {
			return nil, errors.New("Invalid release response")
		}
		if response.Status != 200 {
			return nil, fmt.Errorf("GitHub API HTTP %d", response.Status)
		}
		body, err := boundedReleaseBody(response.Body)
		if err != nil {
			return nil, err
		}
		var raw []map[string]any
		if err := json.Unmarshal([]byte(body), &raw); err != nil {
			return nil, errors.New("Invalid release response")
		}
		out := []PublisherRelease{}
		for _, release := range raw {
			tag, tagOK := release["tag_name"].(string)
			assetsRaw, assetsOK := release["assets"].([]any)
			if !tagOK || !assetsOK {
				return nil, errors.New("Invalid release metadata")
			}
			assets := []ReleaseAsset{}
			for _, rawAsset := range assetsRaw {
				assetMap, ok := rawAsset.(map[string]any)
				if !ok {
					return nil, errors.New("Invalid release metadata")
				}
				asset := ReleaseAsset{
					Name:               stringValue(assetMap["name"]),
					BrowserDownloadURL: stringValue(assetMap["browser_download_url"]),
					Digest:             stringValue(assetMap["digest"]),
				}
				if size, ok := assetMap["size"].(float64); ok {
					asset.Size = size
				}
				if err := ValidatePublisherAsset(repository, tag, asset.Name, asset.BrowserDownloadURL); err != nil {
					return nil, err
				}
				assets = append(assets, asset)
			}
			out = append(out, PublisherRelease{
				TagName:     tag,
				Name:        stringValue(release["name"]),
				Prerelease:  boolValue(release["prerelease"]),
				Draft:       boolValue(release["draft"]),
				Assets:      assets,
				Body:        stringValue(release["body"]),
				PublishedAt: stringValue(release["published_at"]),
				HTMLURL:     stringValue(release["html_url"]),
			})
		}
		// 最新稳定版缺摘要绝不能静默禁用验证更新。
		for _, release := range out {
			if !release.Draft && !release.Prerelease {
				for _, asset := range release.Assets {
					if !sha256DigestRe.MatchString(asset.Digest) {
						return nil, errors.New("Official API asset digest is unavailable")
					}
				}
				break
			}
		}
		return out, nil
	}()
	if err == nil {
		return releases, nil
	}
	apiError = err

	page, err := read("https://github.com/"+repository+"/releases/latest", "text/html")
	if err != nil {
		return nil, err
	}
	if page == nil {
		return nil, errors.New("Invalid release response")
	}
	if page.Status == 404 && repository == "dsanying/VPN" {
		return []PublisherRelease{}, nil // 首个公开版本前
	}
	if page.Status != 200 {
		return nil, fmt.Errorf("Official release metadata unavailable: %s; HTML HTTP %d", jsErrorText(apiError), page.Status)
	}
	pageBody, err := boundedReleaseBody(page.Body)
	if err != nil {
		return nil, err
	}
	if repository == "dsanying/VPN" && htmlNoReleasesRe.MatchString(pageBody) {
		return []PublisherRelease{}, nil
	}
	fragment := ""
	for _, match := range htmlFragmentRe.FindAllString(pageBody, -1) {
		if src := htmlAttribute(match, "src"); strings.Contains(src, "/releases/expanded_assets/") {
			fragment = src
			break
		}
	}
	if fragment == "" {
		return nil, errors.New("Official release page format is unsupported")
	}
	u, err := resolveGithubURL(fragment)
	if err != nil {
		return nil, errors.New("Invalid official stable release fragment")
	}
	segments, segErr := decodedPathSegments(u)
	if segErr != nil || len(segments) == 0 {
		return nil, errors.New("Invalid official stable release fragment")
	}
	tag := segments[len(segments)-1]
	if !githubURLOK(u) || u.RawQuery != "" || u.Fragment != "" ||
		u.EscapedPath() != "/"+repository+"/releases/expanded_assets/"+url.PathEscape(tag) ||
		!releaseTagStrictRe.MatchString(tag) {
		return nil, errors.New("Invalid official stable release fragment")
	}
	result, err := read(u.String(), "text/html")
	if err != nil {
		return nil, err
	}
	if result == nil {
		return nil, errors.New("Invalid release response")
	}
	if result.Status != 200 {
		return nil, fmt.Errorf("Official release assets HTTP %d", result.Status)
	}
	assets, err := ParsePublisherAssets(repository, tag, result.Body)
	if err != nil {
		return nil, err
	}
	return []PublisherRelease{{
		TagName:    tag,
		Assets:     assets,
		Prerelease: false,
		Draft:      false,
		Body:       "",
		HTMLURL:    "https://github.com/" + repository + "/releases/tag/" + tag,
	}}, nil
}

func stringValue(v any) string {
	if s, ok := v.(string); ok {
		return s
	}
	return ""
}

func boolValue(v any) bool {
	if b, ok := v.(bool); ok {
		return b
	}
	return false
}

// ---- gh-proxy 下载候选 ----

var GhProxyPresets = []string{
	"https://gh-proxy.org/",
	"https://ghproxy.net/",
	"https://v4.gh-proxy.org/",
	"https://cdn.gh-proxy.org/",
}

var ghHosts = map[string]bool{
	"raw.githubusercontent.com":     true,
	"github.com":                    true,
	"objects.githubusercontent.com": true,
	"gist.githubusercontent.com":    true,
	"codeload.github.com":           true,
}

// Go regexp 无 lookahead；总长约束在 NormalizeGhProxyPrefix 中显式判断。
var ghProxyHostRe = regexp.MustCompile(`^([a-zA-Z0-9]([a-zA-Z0-9-]{0,61}[a-zA-Z0-9])?\.)+[a-zA-Z]{2,63}(:\d{1,5})?$`)

// NormalizeGhProxyPrefix：裸域名或 https URL → https://host[:port]/；非法返回空。
func NormalizeGhProxyPrefix(input string) string {
	s := strings.TrimRight(strings.TrimSpace(input), "/")
	if s == "" {
		return ""
	}
	withScheme := s
	if !regexp.MustCompile(`(?i)^https?://`).MatchString(s) {
		withScheme = "https://" + s
	}
	u, err := parseCanonicalURL(withScheme)
	if err != nil || u.Scheme != "https" || u.Hostname() == "" || u.RawQuery != "" || u.Fragment != "" {
		return ""
	}
	if u.User != nil {
		if _, hasPassword := u.User.Password(); u.User.Username() != "" || hasPassword {
			return ""
		}
	}
	if u.Path != "/" && u.Path != "" {
		return ""
	}
	hostPort := u.Hostname()
	if u.Port() != "" {
		hostPort += ":" + u.Port()
	}
	if len(hostPort) < 4 || len(hostPort) > 253+6 || !ghProxyHostRe.MatchString(hostPort) {
		return ""
	}
	if u.Port() != "" {
		var port int
		_, _ = fmt.Sscanf(u.Port(), "%d", &port)
		if port < 1 || port > 65535 {
			return ""
		}
	}
	return "https://" + hostPort + "/"
}

// IsGithubHost：GitHub 家族域单一真值；api.github.com 刻意不在表内。
func IsGithubHost(rawURL string) bool {
	u, err := url.Parse(rawURL)
	if err != nil {
		return false
	}
	return ghHosts[strings.ToLower(u.Hostname())]
}

func ApplyGhProxy(prefix, rawURL string) string {
	if prefix == "" || !IsGithubHost(rawURL) {
		return rawURL
	}
	return prefix + rawURL
}

func GhMirrorURL(rawURL, ghPrefix string) string {
	if ghPrefix != "" {
		if proxied := ApplyGhProxy(ghPrefix, rawURL); proxied != rawURL {
			return proxied
		}
	}
	return GhProxyPresets[0] + rawURL
}

// GithubDownloadCandidates：直连优先；用户镜像（若配置）先于内置镜像；重复项按序去重。
// 非 GitHub 域没有镜像语义，只能直连。所有候选字节仍必须用同一官方 digest 校验。
func GithubDownloadCandidates(rawURL, prefix string) ([]string, error) {
	u, err := parseCanonicalURL(rawURL)
	if err != nil || u == nil || u.Scheme != "https" || u.Host == "" || urlHasCredentials(u) {
		return nil, errors.New("Download requires an HTTPS URL without credentials")
	}
	if !IsGithubHost(rawURL) {
		return []string{rawURL}, nil
	}
	preferred := ""
	if prefix != "" {
		preferred = NormalizeGhProxyPrefix(prefix)
	}
	out := []string{}
	seen := map[string]bool{}
	add := func(value string) {
		if value != "" && !seen[value] {
			seen[value] = true
			out = append(out, value)
		}
	}
	add(rawURL)
	if preferred != "" {
		add(preferred + rawURL)
	}
	for _, preset := range GhProxyPresets {
		add(preset + rawURL)
	}
	return out, nil
}
