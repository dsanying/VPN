package platform

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"io"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"
)

const releaseTestDigest = "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"

func releaseHTML(href, hash string) string {
	return `<li><a href="` + href + `">archive</a><clipboard-copy value="sha256:` + hash + `"></clipboard-copy></li>`
}

func TestReleaseTrustChainFallbackAndValidation(t *testing.T) {
	repo := "SagerNet/sing-box"
	assetURL := "https://github.com/" + repo + "/releases/download/v1.14.3/sing-box-1.14.3-darwin-arm64.tar.gz"

	t.Run("API 403 uses official stable page and publisher digest", func(t *testing.T) {
		calls := []string{}
		read := func(ctx context.Context, rawURL, accept string) (*ReleaseResponse, error) {
			calls = append(calls, rawURL)
			switch {
			case strings.Contains(rawURL, "api.github.com"):
				return &ReleaseResponse{Status: 403, Body: "limited"}, nil
			case strings.HasSuffix(rawURL, "/latest"):
				return &ReleaseResponse{Status: 200, Body: `<include-fragment src="/` + repo + `/releases/expanded_assets/v1.14.3"></include-fragment>`}, nil
			default:
				return &ReleaseResponse{Status: 200, Body: releaseHTML(assetURL, releaseTestDigest)}, nil
			}
		}
		releases, err := FetchPublisherReleases(context.Background(), repo, read)
		if err != nil {
			t.Fatal(err)
		}
		if len(releases) != 1 || releases[0].Assets[0].Digest != "sha256:"+releaseTestDigest {
			t.Fatalf("unexpected releases: %#v", releases)
		}
		if len(calls) != 3 {
			t.Fatalf("calls=%v", calls)
		}
	})

	t.Run("valid API release avoids HTML requests", func(t *testing.T) {
		calls := 0
		body := `[{"tag_name":"v1.14.3","name":"v1.14.3","prerelease":false,"draft":false,"body":"notes","assets":[{"name":"sing-box-1.14.3-darwin-arm64.tar.gz","browser_download_url":"` + assetURL + `","digest":"sha256:` + releaseTestDigest + `","size":7}]}]`
		releases, err := FetchPublisherReleases(context.Background(), repo, func(context.Context, string, string) (*ReleaseResponse, error) {
			calls++
			return &ReleaseResponse{Status: 200, Body: body}, nil
		})
		if err != nil {
			t.Fatal(err)
		}
		if len(releases) != 1 || calls != 1 || releases[0].Name != "v1.14.3" {
			t.Fatalf("releases=%#v calls=%d", releases, calls)
		}
	})

	t.Run("rejects another publisher host malformed digest and duplicate names", func(t *testing.T) {
		badSources := []string{
			releaseHTML(strings.Replace(assetURL, repo, "attacker/repo", 1), releaseTestDigest),
			releaseHTML(strings.Replace(assetURL, "github.com", "example.com", 1), releaseTestDigest),
			releaseHTML(assetURL, "bad"),
			releaseHTML(assetURL, releaseTestDigest) + releaseHTML(assetURL, releaseTestDigest),
		}
		for _, source := range badSources {
			if _, err := ParsePublisherAssets(repo, "v1.14.3", source); err == nil {
				t.Fatalf("accepted hostile asset source: %q", source)
			}
		}
	})

	t.Run("empty public software repository is not a fabricated update", func(t *testing.T) {
		releases, err := FetchPublisherReleases(context.Background(), "dsanying/VPN", func(context.Context, string, string) (*ReleaseResponse, error) {
			return &ReleaseResponse{Status: 404, Body: ""}, nil
		})
		if err != nil || len(releases) != 0 {
			t.Fatalf("releases=%#v err=%v", releases, err)
		}
	})

	t.Run("fallback rejects external and prerelease fragments", func(t *testing.T) {
		for _, fragment := range []string{"https://example.com/assets", "/" + repo + "/releases/expanded_assets/v1.15.0-beta.1"} {
			_, err := FetchPublisherReleases(context.Background(), repo, func(ctx context.Context, rawURL, accept string) (*ReleaseResponse, error) {
				if strings.Contains(rawURL, "api.github.com") {
					return &ReleaseResponse{Status: 403, Body: ""}, nil
				}
				return &ReleaseResponse{Status: 200, Body: `<include-fragment src="` + fragment + `"></include-fragment>`}, nil
			})
			if err == nil {
				t.Fatalf("accepted fragment %q", fragment)
			}
		}
	})

	t.Run("unsupported HTML fails closed", func(t *testing.T) {
		_, err := FetchPublisherReleases(context.Background(), repo, func(context.Context, string, string) (*ReleaseResponse, error) {
			return &ReleaseResponse{Status: 200, Body: "changed markup"}, nil
		})
		if err == nil {
			t.Fatal("accepted unsupported HTML")
		}
	})
}

func TestPublisherURLCanonicalizationMatchesJavaScript(t *testing.T) {
	repo := "dsanying/VPN"
	canonical := "https://github.com/" + repo + "/releases/download/v1.0.0/app.dmg"
	for _, raw := range []string{
		"https://github.com:443/" + repo + "/releases/download/v1.0.0/app.dmg",
		"https://GITHUB.COM/" + repo + "/releases/download/v1.0.0/app.dmg",
		"https://@github.com/" + repo + "/releases/download/v1.0.0/app.dmg",
		"https://github.com/" + repo + "/releases/download/v1.0.0/./app.dmg",
		"https://github.com/" + repo + "/releases/download/v1.0.0/x/../app.dmg",
	} {
		if err := ValidatePublisherAsset(repo, "v1.0.0", "app.dmg", raw); err != nil {
			t.Fatalf("canonical equivalent rejected: %s: %v", raw, err)
		}
	}
	if err := ValidatePublisherAsset(repo, "v1.0.0", "app.dmg", canonical); err != nil {
		t.Fatal(err)
	}
	for _, hostile := range []string{
		"https://github.com:444/" + repo + "/releases/download/v1.0.0/app.dmg",
		"https://user@github.com/" + repo + "/releases/download/v1.0.0/app.dmg",
		"https://github.com/" + repo + "/releases/download/v1.0.0/..%2fapp.dmg",
	} {
		if err := ValidatePublisherAsset(repo, "v1.0.0", "app.dmg", hostile); err == nil {
			t.Fatalf("hostile noncanonical asset accepted: %s", hostile)
		}
	}
}

func TestReleaseMetadataDeadlineCannotBlockFallback(t *testing.T) {
	calls := []string{}
	read := func(ctx context.Context, rawURL, accept string) (*ReleaseResponse, error) {
		calls = append(calls, rawURL)
		if strings.Contains(rawURL, "api.github.com") {
			// 故意忽略 ctx： deadline 必须在本层竞速生效，不能依赖宿主传输尊重取消。
			select {}
		}
		return &ReleaseResponse{Status: 200, Body: `<h2 data-view-component="true">There aren’t any releases here</h2>`}, nil
	}
	releases, err := fetchPublisherReleasesWithDeadline(context.Background(), "dsanying/VPN", read, 20*time.Millisecond)
	if err != nil {
		t.Fatal(err)
	}
	if len(releases) != 0 {
		t.Fatalf("releases=%#v", releases)
	}
	if len(calls) != 2 || !strings.Contains(calls[0], "api.github.com") || !strings.Contains(calls[1], "github.com/dsanying/VPN/releases/latest") {
		t.Fatalf("calls=%v", calls)
	}
}

func TestReleaseMetadataEveryRouteTimesOutWhenReaderIgnoresCancellation(t *testing.T) {
	calls := 0
	read := func(ctx context.Context, rawURL, accept string) (*ReleaseResponse, error) {
		calls++
		select {} // 永不返回且忽略 ctx
	}
	_, err := fetchPublisherReleasesWithDeadline(context.Background(), "dsanying/VPN", read, 10*time.Millisecond)
	if err == nil || !strings.Contains(err.Error(), "timed out") {
		t.Fatalf("err=%v", err)
	}
	if calls != 2 { // API 和 latest 页面各一次；页面失败即终止，不虚构资产页
		t.Fatalf("calls=%d", calls)
	}
}

func TestGithubDownloadCandidateOrdering(t *testing.T) {
	gh := "https://github.com/a/b/releases/download/v1/x.zip"
	got, err := GithubDownloadCandidates(gh, "https://my.mirror/")
	if err != nil {
		t.Fatal(err)
	}
	want := []string{
		gh,
		"https://my.mirror/" + gh,
		"https://gh-proxy.org/" + gh,
		"https://ghproxy.net/" + gh,
		"https://v4.gh-proxy.org/" + gh,
		"https://cdn.gh-proxy.org/" + gh,
	}
	if strings.Join(got, "\n") != strings.Join(want, "\n") {
		t.Fatalf("got %q want %q", got, want)
	}
	nonGH, err := GithubDownloadCandidates("https://example.com/x.zip", "https://my.mirror/")
	if err != nil || len(nonGH) != 1 {
		t.Fatalf("nonGH=%v err=%v", nonGH, err)
	}
	if NormalizeGhProxyPrefix("gh-proxy.org") != "https://gh-proxy.org/" ||
		NormalizeGhProxyPrefix("https://GH-PROXY.org:0443") != "https://gh-proxy.org/" ||
		NormalizeGhProxyPrefix("http://x.com") != "" ||
		NormalizeGhProxyPrefix("https://x.com/path") != "" ||
		NormalizeGhProxyPrefix("https://x.com:65536") != "" {
		t.Fatal("proxy prefix normalization drifted")
	}
	if IsGithubHost("https://api.github.com/repos/a/b") {
		t.Fatal("api.github.com must stay outside download mirror host set")
	}
}

func TestUpdateAssetSelectors(t *testing.T) {
	asset := func(name string) ReleaseAsset {
		return ReleaseAsset{Name: name, BrowserDownloadURL: "https://x/" + url.PathEscape(name)}
	}
	release := []ReleaseAsset{
		asset("暗影VPN-4.0.4-linux-amd64.deb"),
		asset("暗影VPN-4.0.4-linux-x86_64.AppImage"),
		asset("暗影VPN-4.0.4-mac-arm64.dmg"),
		asset("暗影VPN-4.0.4-win-x64-portable.exe"),
		asset("暗影VPN-4.0.4-win-x64-setup.exe"),
	}
	if got := FindSuitableUpdateAsset(release, "win32", "x64", true); got == nil || got.Name != "暗影VPN-4.0.4-win-x64-portable.exe" {
		t.Fatalf("windows loose got %#v", got)
	}
	if got := FindSuitableUpdateAsset(release, "win32", "x64", false); got == nil || got.Name != "暗影VPN-4.0.4-win-x64-setup.exe" {
		t.Fatalf("windows installed got %#v", got)
	}
	if got := FindSuitableUpdateAsset(release, "linux", "x64", true); got == nil || !strings.HasSuffix(got.Name, ".AppImage") {
		t.Fatalf("linux loose got %#v", got)
	}
	if got := FindSuitableUpdateAsset(release, "linux", "x64", false); got == nil || !strings.HasSuffix(got.Name, ".deb") {
		t.Fatalf("linux installed got %#v", got)
	}
	if got := FindSuitableUpdateAsset(release, "freebsd", "x64", false); got != nil {
		t.Fatalf("unsupported platform selected %q", got.Name)
	}

	coreAssets := []ReleaseAsset{
		asset("sing-box-1.13.0-windows-amd64.zip"),
		asset("sing-box-1.13.0-windows-amd64-with-naive.zip"),
	}
	if got := FindSuitableSingboxAsset(coreAssets, "win32", "x64"); got == nil || !strings.Contains(got.Name, "with-naive") {
		t.Fatalf("core preference got %#v", got)
	}
	if got := FindSuitableSingboxAsset(coreAssets, "darwin", "riscv64"); got != nil {
		t.Fatalf("unsupported core arch selected %q", got.Name)
	}
	if digest, ok := NormalizeAssetDigest(ReleaseAsset{Digest: "sha256:" + strings.ToUpper(releaseTestDigest)}); !ok || digest != releaseTestDigest {
		t.Fatalf("digest=%q ok=%v", digest, ok)
	}
	for _, bad := range []string{"", releaseTestDigest, "md5:aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa", "sha256:gggggggggggggggggggggggggggggggggggggggggggggggggggggggggggggggg"} {
		if _, ok := NormalizeAssetDigestString(bad); ok {
			t.Fatalf("accepted digest shape %q", bad)
		}
	}
}

type fakeDownloadTransport struct {
	requests []string
	handler  func(rawURL string, call int) (*DownloadResponse, error)
}

func (f *fakeDownloadTransport) Get(ctx context.Context, rawURL string) (*DownloadResponse, error) {
	f.requests = append(f.requests, rawURL)
	return f.handler(rawURL, len(f.requests))
}

func contentLengthResponse(body []byte) *DownloadResponse {
	return &DownloadResponse{
		Status:  200,
		Headers: map[string]string{"content-length": strconv.Itoa(len(body))},
		Body:    io.NopCloser(strings.NewReader(string(body))),
	}
}

func sha256HexBytes(body []byte) string {
	sum := sha256.Sum256(body)
	return hex.EncodeToString(sum[:])
}

func TestVerifiedDownloadTrustAndCleanup(t *testing.T) {
	body := []byte("official example package")
	sha := sha256HexBytes(body)
	official := "https://github.com/dsanying/VPN/releases/download/v0.2.0/example.dmg"

	t.Run("accepts only expected official bytes", func(t *testing.T) {
		dir := t.TempDir()
		transport := &fakeDownloadTransport{handler: func(string, int) (*DownloadResponse, error) {
			return contentLengthResponse(body), nil
		}}
		dest := filepath.Join(dir, "valid.dmg")
		result, err := DownloadVerified(context.Background(), transport, VerifiedDownloadRequest{
			Kind: AppDownload, URL: official, Destination: dest, ExpectedSize: int64(len(body)), ExpectedSHA256: sha,
		})
		if err != nil {
			t.Fatal(err)
		}
		got, _ := os.ReadFile(dest)
		if string(got) != string(body) || result.SHA256 != sha {
			t.Fatalf("bytes mismatch result=%#v", result)
		}
	})

	t.Run("same-size substitution tries mirrors with same digest and leaves no installer", func(t *testing.T) {
		dir := t.TempDir()
		transport := &fakeDownloadTransport{handler: func(string, int) (*DownloadResponse, error) {
			return contentLengthResponse(body), nil
		}}
		dest := filepath.Join(dir, "bad.dmg")
		wrong := strings.Repeat("b", 64)
		_, err := DownloadVerified(context.Background(), transport, VerifiedDownloadRequest{
			Kind: AppDownload, URL: official, Destination: dest, ExpectedSize: int64(len(body)), ExpectedSHA256: wrong,
		})
		if err == nil || !strings.Contains(err.Error(), "SHA-256") {
			t.Fatalf("err=%v", err)
		}
		if len(transport.requests) != 1+len(GhProxyPresets) {
			t.Fatalf("requests=%v", transport.requests)
		}
		if _, statErr := os.Stat(dest); !os.IsNotExist(statErr) {
			t.Fatalf("partial installer left behind")
		}
	})

	t.Run("missing digest stops before any request or file", func(t *testing.T) {
		transport := &fakeDownloadTransport{handler: func(string, int) (*DownloadResponse, error) {
			return contentLengthResponse(body), nil
		}}
		_, err := DownloadVerified(context.Background(), transport, VerifiedDownloadRequest{
			Kind: AppDownload, URL: official, Destination: filepath.Join(t.TempDir(), "missing.dmg"), ExpectedSize: int64(len(body)),
		})
		if err == nil || !strings.Contains(err.Error(), "官方 SHA-256") {
			t.Fatalf("err=%v", err)
		}
		if len(transport.requests) != 0 {
			t.Fatalf("requests=%v", transport.requests)
		}
	})

	t.Run("core HTTP failure advances to mirror with same digest and cleans failures", func(t *testing.T) {
		dir := t.TempDir()
		transport := &fakeDownloadTransport{handler: func(rawURL string, call int) (*DownloadResponse, error) {
			if call == 1 {
				return &DownloadResponse{Status: 503, Headers: map[string]string{}, Body: io.NopCloser(strings.NewReader(""))}, nil
			}
			return contentLengthResponse(body), nil
		}}
		result, err := DownloadVerified(context.Background(), transport, VerifiedDownloadRequest{
			Kind: CoreDownload, URL: "https://github.com/x/core.tar.gz", ExpectedSHA256: sha, TempDir: dir, Platform: "linux",
		})
		if err != nil {
			t.Fatal(err)
		}
		if len(transport.requests) != 2 {
			t.Fatalf("requests=%v", transport.requests)
		}
		entries, _ := os.ReadDir(dir)
		if len(entries) != 1 || entries[0].Name() != filepath.Base(result.Path) {
			t.Fatalf("temp dir entries=%v result=%s", entries, result.Path)
		}
	})

	t.Run("never follows redirect to HTTP even when bytes would match", func(t *testing.T) {
		dir := t.TempDir()
		transport := &fakeDownloadTransport{handler: func(string, int) (*DownloadResponse, error) {
			return &DownloadResponse{Status: 302, Headers: map[string]string{"location": "http://example.com/core.tar.gz"}, Body: io.NopCloser(strings.NewReader(""))}, nil
		}}
		_, err := DownloadVerified(context.Background(), transport, VerifiedDownloadRequest{
			Kind: CoreDownload, URL: "https://example.com/core.tar.gz", ExpectedSHA256: sha, TempDir: dir, Platform: "linux",
		})
		if err == nil || !strings.Contains(err.Error(), "重定向不安全") {
			t.Fatalf("err=%v", err)
		}
		entries, _ := os.ReadDir(dir)
		if len(entries) != 0 {
			t.Fatalf("temp files left: %v", entries)
		}
	})

	t.Run("cancel removes partial file and never falls through to mirrors", func(t *testing.T) {
		dir := t.TempDir()
		ctx, cancel := context.WithCancel(context.Background())
		transport := &fakeDownloadTransport{handler: func(string, int) (*DownloadResponse, error) {
			cancel()
			return contentLengthResponse(body), nil
		}}
		dest := filepath.Join(dir, "cancel.dmg")
		_, err := DownloadVerified(ctx, transport, VerifiedDownloadRequest{
			Kind: AppDownload, URL: official, Destination: dest, ExpectedSize: int64(len(body)), ExpectedSHA256: sha,
		})
		if err == nil {
			t.Fatal("cancelled download succeeded")
		}
		if len(transport.requests) != 1 {
			t.Fatalf("cancellation entered mirror chain: %v", transport.requests)
		}
		if _, statErr := os.Stat(dest); !os.IsNotExist(statErr) {
			t.Fatalf("cancelled partial left behind")
		}
	})

	t.Run("core malformed redirect uses core error wording", func(t *testing.T) {
		transport := &fakeDownloadTransport{handler: func(string, int) (*DownloadResponse, error) {
			return &DownloadResponse{Status: 302, Headers: map[string]string{"location": "http://[::1"}, Body: io.NopCloser(strings.NewReader(""))}, nil
		}}
		_, err := DownloadVerified(context.Background(), transport, VerifiedDownloadRequest{
			Kind: CoreDownload, URL: "https://example.com/core.tar.gz", ExpectedSHA256: sha, TempDir: t.TempDir(), Platform: "linux",
		})
		if err == nil || !strings.Contains(err.Error(), "内核下载重定向无效") {
			t.Fatalf("err=%v", err)
		}
	})
}

func TestInstallTimeReverificationEvidenceChain(t *testing.T) {
	body := []byte("official example package")
	sha := sha256HexBytes(body)
	dir := t.TempDir()
	dest := filepath.Join(dir, "verified.dmg")
	store := NewVerifiedDownloadStore()
	transport := &fakeDownloadTransport{handler: func(string, int) (*DownloadResponse, error) {
		return contentLengthResponse(body), nil
	}}
	_, err := DownloadVerified(context.Background(), transport, VerifiedDownloadRequest{
		Kind: AppDownload, URL: "https://example.com/app.dmg", Destination: dest,
		ExpectedSize: int64(len(body)), ExpectedSHA256: sha, VerifiedStore: store,
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := store.Verify(dest); err != nil {
		t.Fatalf("fresh verified installer rejected: %v", err)
	}
	if err := os.WriteFile(dest, []byte("same length evil bytes"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := store.Verify(dest); err == nil || err.Error() != "安装包已变化，SHA-256 校验失败" {
		t.Fatalf("mutated installer err=%v", err)
	}
	store.Delete(dest)
	if err := store.Verify(dest); err == nil || err.Error() != "安装包未经官方 SHA-256 校验，拒绝安装" {
		t.Fatalf("unverified installer err=%v", err)
	}
}

func TestCoreUpdateDecisionBandAndPlatformRejection(t *testing.T) {
	assetFor := func(version string) ReleaseAsset {
		return ReleaseAsset{
			Name: "sing-box-" + version + "-linux-amd64.tar.gz", BrowserDownloadURL: "https://github.com/SagerNet/sing-box/releases/download/v" + version + "/sing-box-" + version + "-linux-amd64.tar.gz", Digest: "sha256:" + releaseTestDigest,
		}
	}
	releases := []PublisherRelease{{TagName: "v1.14.0", Assets: []ReleaseAsset{assetFor("1.14.0")}}}
	got := DecideCoreUpdate(CoreUpdateDecisionInput{
		Releases: releases, CurrentVersion: "1.13.13", RestrictCompatible: true, VerifiedCeiling: 1014,
		BundledCoreVersion: "1.14.2", Platform: "linux", Arch: "x64",
	})
	if !got.HasUpdate || got.DownloadSHA256 != releaseTestDigest {
		t.Fatalf("verified ceiling did not ratchet open: %#v", got)
	}
	crossReleases := []PublisherRelease{{TagName: "v1.15.0", Assets: []ReleaseAsset{assetFor("1.15.0")}}}
	got = DecideCoreUpdate(CoreUpdateDecisionInput{
		Releases: crossReleases, CurrentVersion: "1.14.0", RestrictCompatible: true,
		BundledCoreVersion: "1.14.2", Platform: "linux", Arch: "x64",
	})
	if got.HasUpdate || !strings.Contains(got.Error, "跨越兼容版本带") {
		t.Fatalf("cross-band gate drifted: %#v", got)
	}
	got = DecideCoreUpdate(CoreUpdateDecisionInput{
		Releases: crossReleases, CurrentVersion: "1.13.13", RestrictCompatible: false,
		BundledCoreVersion: "1.14.2", Platform: "darwin", Arch: "riscv64",
	})
	if got.HasUpdate || got.Error != "未找到适合当前平台的构建 (Platform: darwin, Arch: riscv64)" {
		t.Fatalf("platform rejection drifted: %#v", got)
	}
}

func TestCompareSemverPrereleaseOrdering(t *testing.T) {
	if CompareSemver("1.14.0-alpha.32", "1.14.0") >= 0 ||
		CompareSemver("1.14.0-alpha.32", "1.14.0-alpha.33") >= 0 ||
		CompareSemver("v1.14.0+naive", "1.14.0") != 0 {
		t.Fatal("semver ordering drifted")
	}
}

func TestReleaseHostileAPIDigestFailsClosed(t *testing.T) {
	repo := "SagerNet/sing-box"
	assetURL := "https://github.com/" + repo + "/releases/download/v1.14.3/x.tar.gz"
	body := `[{"tag_name":"v1.14.3","prerelease":false,"draft":false,"assets":[{"name":"x.tar.gz","browser_download_url":"` + assetURL + `","digest":""}]}]`
	_, err := FetchPublisherReleases(context.Background(), repo, func(ctx context.Context, rawURL, accept string) (*ReleaseResponse, error) {
		if strings.Contains(rawURL, "api.github.com") {
			return &ReleaseResponse{Status: 200, Body: body}, nil
		}
		// API 因缺 digest 被判无效后可走官方 HTML fallback；但 fallback 同样不能提供可信摘要时，
		// 结果必须失败，绝不静默退化成未校验更新。
		return &ReleaseResponse{Status: 200, Body: "changed markup"}, nil
	})
	if err == nil || err.Error() != "Official release page format is unsupported" {
		t.Fatalf("err=%v", err)
	}
}
