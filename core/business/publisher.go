package business

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"regexp"
	"strings"
	"time"
)

// ---- publisher-release-source.ts + gh-proxy.ts（下载候选部分）移植 ----
// 可信发布者元数据独立于下载镜像。

type ReleaseAsset struct {
	Name               string  `json:"name"`
	BrowserDownloadURL string  `json:"browser_download_url"`
	Digest             string  `json:"digest,omitempty"`
	Size               float64 `json:"size,omitempty"`
}

type PublisherRelease struct {
	TagName     string         `json:"tag_name"`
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

var releaseRepositories = map[string]bool{"dsanying/VPN": true, "SagerNet/sing-box": true}

const maxReleaseBytes = 16 * 1024 * 1024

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

func htmlAttribute(tag, name string) string {
	re := regexp.MustCompile(`(?is)\s` + regexp.QuoteMeta(name) + `\s*=\s*(["'])(.*?)\1`)
	match := re.FindStringSubmatch(tag)
	if match == nil {
		return ""
	}
	value := match[2]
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

// ValidatePublisherAsset：发布资产 URL 形状硬校验。
func ValidatePublisherAsset(repository, tag, name, raw string) error {
	if err := repositoryGuard(repository); err != nil {
		return err
	}
	u, err := url.Parse(raw)
	if err != nil {
		return errors.New("Invalid publisher release asset")
	}
	segments := []string{}
	for _, seg := range strings.Split(u.Path, "/") {
		if seg == "" {
			continue
		}
		decoded, err := url.PathUnescape(seg)
		if err != nil {
			decoded = seg
		}
		segments = append(segments, decoded)
	}
	joined := strings.Join(segments, "/")
	expected := repository + "/releases/download/" + tag + "/" + name
	hostValid := u.Scheme == "https" && u.Host == "github.com"
	if !hostValid || u.User != nil || u.RawQuery != "" || u.Fragment != "" ||
		!releaseAssetTagRe.MatchString(tag) || name == "" || strings.ContainsAny(name, `/\`) ||
		joined != expected || len(segments) != 6 {
		return errors.New("Invalid publisher release asset")
	}
	return nil
}

// ParsePublisherAssets：HTML 资产页解析；摘要歧义/缺失即拒绝。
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
			continue // 源码归档非安装资产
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
		u, err := url.Parse(anchor)
		if err != nil {
			return nil, errors.New("Invalid publisher release asset")
		}
		if !u.IsAbs() {
			u = u.ResolveReference(mustParseURL("https://github.com"))
		}
		parts := strings.Split(u.Path, "/")
		name := parts[len(parts)-1]
		if decoded, err := url.PathUnescape(name); err == nil {
			name = decoded
		}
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

func mustParseURL(raw string) *url.URL {
	u, _ := url.Parse(raw)
	return u
}

// ReleaseRead：读取元数据的宿主原语。
type ReleaseRead func(ctx context.Context, rawURL, accept string) (*ReleaseResponse, error)

// FetchPublisherReleases：API 优先，HTML 兜底；每次尝试 15s 有界。
func FetchPublisherReleases(ctx context.Context, repository string, read ReleaseRead) ([]PublisherRelease, error) {
	if err := repositoryGuard(repository); err != nil {
		return nil, err
	}
	boundedRead := func(rawURL, accept string) (*ReleaseResponse, error) {
		attemptCtx, cancel := context.WithTimeout(ctx, 15*time.Second)
		defer cancel()
		return read(attemptCtx, rawURL, accept)
	}
	return fetchBoundedPublisherReleases(repository, boundedRead)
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
				assetMap, ok := asMap(rawAsset)
				if !ok {
					return nil, errors.New("Invalid release metadata")
				}
				asset := ReleaseAsset{
					Name:               asStr(assetMap["name"]),
					BrowserDownloadURL: asStr(assetMap["browser_download_url"]),
					Digest:             asStr(assetMap["digest"]),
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
				TagName:    tag,
				Prerelease: asBool(release["prerelease"]),
				Draft:      asBool(release["draft"]),
				Assets:     assets,
				Body:       asStr(release["body"]),
				HTMLURL:    asStr(release["html_url"]),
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
	if page.Status == 404 && repository == "dsanying/VPN" {
		return []PublisherRelease{}, nil // 首个公开版本前
	}
	if page.Status != 200 {
		return nil, fmt.Errorf("Official release metadata unavailable: %v; HTML HTTP %d", apiError, page.Status)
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
	u, err := url.Parse(fragment)
	if err != nil {
		return nil, errors.New("Invalid official stable release fragment")
	}
	if !u.IsAbs() {
		u = u.ResolveReference(mustParseURL("https://github.com"))
	}
	parts := strings.Split(u.Path, "/")
	tag := parts[len(parts)-1]
	if decoded, err := url.PathUnescape(tag); err == nil {
		tag = decoded
	}
	hostValid := u.Scheme == "https" && u.Host == "github.com"
	if !hostValid || u.User != nil || u.RawQuery != "" || u.Fragment != "" ||
		u.Path != "/"+repository+"/releases/expanded_assets/"+tag ||
		!releaseTagStrictRe.MatchString(tag) {
		return nil, errors.New("Invalid official stable release fragment")
	}
	result, err := read(u.String(), "text/html")
	if err != nil {
		return nil, err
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

// ---- gh-proxy 下载候选 ----

var ghProxyPresets = []string{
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

func isGithubHost(rawURL string) bool {
	u, err := url.Parse(rawURL)
	if err != nil {
		return false
	}
	return ghHosts[u.Hostname()]
}

// GithubDownloadCandidates：有序下载传输；字节仍须发布者摘要验证。
// （宿主加速前缀的规范化归宿主侧；本路径对应 mobile 无用户前缀调用。）
func GithubDownloadCandidates(rawURL string) ([]string, error) {
	u, err := url.Parse(rawURL)
	if err != nil || u.Scheme != "https" || u.User != nil {
		return nil, errors.New("Download requires an HTTPS URL without credentials")
	}
	if !isGithubHost(rawURL) {
		return []string{rawURL}, nil
	}
	out := []string{rawURL}
	seen := map[string]bool{rawURL: true}
	for _, prefix := range ghProxyPresets {
		candidate := prefix + rawURL
		if !seen[candidate] {
			seen[candidate] = true
			out = append(out, candidate)
		}
	}
	return out, nil
}
