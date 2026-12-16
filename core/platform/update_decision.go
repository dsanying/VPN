package platform

import (
	"fmt"
	"sort"
	"strings"
	"time"
)

// AppUpdateInfo 是桌面 App 更新弹窗/下载共用的纯数据面。
type AppUpdateInfo struct {
	Version      string
	Title        string
	ReleaseNotes string
	DownloadURL  string
	FileSize     float64
	PublishedAt  string
	IsPrerelease bool
	FileName     string
}

type AppUpdateDecision struct {
	HasUpdate bool
	Info      *AppUpdateInfo
	Reason    string
}

// DecideAppUpdate：UpdateService.checkForUpdate 的选择半。排序、跳过版本、平台资产
// 与版本比较都在这里；网络读取、弹窗与安装不在。
func DecideAppUpdate(releases []PublisherRelease, currentVersion string, includePrerelease bool, skippedVersion, platform, arch string, looseForm bool) AppUpdateDecision {
	valid := []PublisherRelease{}
	for _, release := range releases {
		if includePrerelease || !release.Prerelease {
			valid = append(valid, release)
		}
	}
	sort.SliceStable(valid, func(i, j int) bool {
		// JS `new Date(x).getTime()` 对非法值是 NaN；sort comparator 得 NaN 按 0 处理。
		ai, aOK := publishedAtMillisOK(valid[i].PublishedAt)
		bi, bOK := publishedAtMillisOK(valid[j].PublishedAt)
		if !aOK || !bOK {
			return false
		}
		return ai > bi
	})
	if len(valid) == 0 {
		return AppUpdateDecision{Reason: "未找到任何发布版本"}
	}
	latest := valid[0]
	latestVersion := strings.TrimPrefix(latest.TagName, "v")
	if CompareSemver(latestVersion, currentVersion) <= 0 {
		return AppUpdateDecision{Reason: "当前已是最新版本"}
	}
	asset := FindSuitableUpdateAsset(latest.Assets, platform, arch, looseForm)
	if asset == nil {
		return AppUpdateDecision{Reason: "未找到适合当前平台的安装包"}
	}
	if skippedVersion == latestVersion {
		return AppUpdateDecision{Reason: "此版本已被跳过"}
	}
	return AppUpdateDecision{
		HasUpdate: true,
		Info: &AppUpdateInfo{
			Version:      latest.TagName,
			Title:        firstNonEmpty(latest.Name, latest.TagName),
			ReleaseNotes: latest.Body,
			DownloadURL:  asset.BrowserDownloadURL,
			FileSize:     asset.Size,
			PublishedAt:  latest.PublishedAt,
			IsPrerelease: latest.Prerelease,
			FileName:     asset.Name,
		},
	}
}

func publishedAtMillisOK(value string) (int64, bool) {
	t, err := time.Parse(time.RFC3339, value)
	if err != nil {
		return 0, false
	}
	return t.UnixMilli(), true
}

func firstNonEmpty(value, fallback string) string {
	if value != "" {
		return value
	}
	return fallback
}

// CoreUpdateCheckResult 对应 CoreUpdateService.checkUpdate 的可序列化结果。
type CoreUpdateCheckResult struct {
	HasUpdate      bool
	CurrentVersion string
	LatestVersion  string
	DownloadURL    string
	DownloadSHA256 string
	ReleaseNotes   string
	CrossBand      bool
	Error          string
}

type CoreUpdateDecisionInput struct {
	Releases           []PublisherRelease
	CurrentVersion     string
	CoreBuild          string // "official" / "fork" / "unknown"
	RestrictCompatible bool
	VerifiedCeiling    int
	BundledCoreVersion string
	Platform           string
	Arch               string
	KnownBad           func(version string) bool
}

// DecideCoreUpdate：CoreUpdateService.checkUpdate 的纯决策半。它只选择候选与官方 digest；
// 下载、预检、落位、备份与提权均不在此层。
func DecideCoreUpdate(input CoreUpdateDecisionInput) CoreUpdateCheckResult {
	current := input.CurrentVersion
	if input.CoreBuild == "fork" {
		return CoreUpdateCheckResult{
			HasUpdate:      false,
			CurrentVersion: current,
			Error:          "当前为第三方（非官方）内核，已禁用在线更新；如需恢复官方更新，请先回滚或重置到出厂内核",
		}
	}
	if len(input.Releases) == 0 {
		return CoreUpdateCheckResult{CurrentVersion: current, Error: "未找到发布版本"}
	}
	valid := []PublisherRelease{}
	for _, release := range input.Releases {
		if !release.Prerelease {
			valid = append(valid, release)
		}
	}
	if len(valid) == 0 {
		return CoreUpdateCheckResult{CurrentVersion: current, Error: "未找到正式版本"}
	}
	latestRelease := valid[0]
	latest := strings.TrimPrefix(latestRelease.TagName, "v")
	if CompareSemver(latest, current) <= 0 {
		return CoreUpdateCheckResult{CurrentVersion: current}
	}
	if input.KnownBad != nil && input.KnownBad(latest) {
		return CoreUpdateCheckResult{
			CurrentVersion: current,
			LatestVersion:  latest,
			Error:          fmt.Sprintf("版本 %s 与当前配置不兼容（已跳过）；如需仍可手动更新", latest),
		}
	}
	if input.RestrictCompatible {
		latestEncoded, latestOK := EncodeMajorMinor(latest)
		currentEncoded, currentOK := EncodeMajorMinor(current)
		bundled, _ := EncodeMajorMinor(input.BundledCoreVersion)
		cur := 0
		if currentOK {
			cur = currentEncoded
		}
		effectiveCeiling := max(bundled, cur, input.VerifiedCeiling)
		if latestOK && latestEncoded > effectiveCeiling {
			return CoreUpdateCheckResult{
				CurrentVersion: current,
				LatestVersion:  latest,
				Error:          fmt.Sprintf("新版本 %s 跨越兼容版本带，建议随 App 升级（可在设置关闭\"仅兼容版本带内更新\"以手动尝试）", latest),
			}
		}
	}
	asset := FindSuitableSingboxAsset(latestRelease.Assets, input.Platform, input.Arch)
	if asset == nil {
		return CoreUpdateCheckResult{
			CurrentVersion: current,
			Error:          fmt.Sprintf("未找到适合当前平台的构建 (Platform: %s, Arch: %s)", input.Platform, input.Arch),
		}
	}
	digest, _ := NormalizeAssetDigest(*asset)
	return CoreUpdateCheckResult{
		HasUpdate:      true,
		CurrentVersion: current,
		LatestVersion:  latest,
		DownloadURL:    asset.BrowserDownloadURL,
		DownloadSHA256: digest,
		ReleaseNotes:   latestRelease.Body,
		CrossBand:      !SameMajorMinor(latest, current),
	}
}

// CollectAssetDigests：从官方 releases 重建「下载 URL → sha256」映射。
// 这是重启后冷缓存重新取证的唯一来源；调用方不得接受 IPC/本地状态传入的 digest。
func CollectAssetDigests(releases []PublisherRelease) map[string]string {
	out := map[string]string{}
	for _, release := range releases {
		for _, asset := range release.Assets {
			if digest, ok := NormalizeAssetDigest(asset); ok && asset.BrowserDownloadURL != "" {
				out[asset.BrowserDownloadURL] = digest
			}
		}
	}
	return out
}
