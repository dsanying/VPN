package platform

import (
	"regexp"
	"strings"
)

var assetSHA256Re = regexp.MustCompile(`^sha256:([0-9a-fA-F]{64})$`)

// NormalizeAssetDigest：官方 asset.digest（sha256:<64hex>）→ 小写裸 hex。
// 形状不符一律失败；这里绝不兜底放行，调用方必须 fail-closed。
func NormalizeAssetDigest(asset ReleaseAsset) (string, bool) {
	return NormalizeAssetDigestString(asset.Digest)
}

// NormalizeAssetDigestString 与 NormalizeAssetDigest 同语义，供 API JSON 原始值使用。
func NormalizeAssetDigestString(raw string) (string, bool) {
	m := assetSHA256Re.FindStringSubmatch(strings.TrimSpace(raw))
	if m == nil {
		return "", false
	}
	return strings.ToLower(m[1]), true
}

// FindSuitableUpdateAsset：App 安装包资产选择。platform 为 win32/darwin/linux，
// looseForm 表示 Windows portable / Linux AppImage 运行形态；不支持平台返回 nil。
func FindSuitableUpdateAsset(assets []ReleaseAsset, platform, arch string, looseForm bool) *ReleaseAsset {
	first := func(list []ReleaseAsset, pred func(ReleaseAsset) bool) *ReleaseAsset {
		for i := range list {
			if pred(list[i]) {
				asset := list[i]
				return &asset
			}
		}
		return nil
	}
	switch platform {
	case "win32":
		winExe := []ReleaseAsset{}
		for _, asset := range assets {
			if strings.HasSuffix(asset.Name, ".exe") && strings.Contains(asset.Name, "win") {
				winExe = append(winExe, asset)
			}
		}
		if len(winExe) == 0 {
			return nil
		}
		isPortable := func(a ReleaseAsset) bool { return strings.Contains(strings.ToLower(a.Name), "portable") }
		isSetup := func(a ReleaseAsset) bool { return strings.Contains(strings.ToLower(a.Name), "setup") }
		if looseForm {
			if a := first(winExe, isPortable); a != nil {
				return a
			}
			if a := first(winExe, func(x ReleaseAsset) bool { return !isSetup(x) }); a != nil {
				return a
			}
			return &winExe[0]
		}
		if a := first(winExe, isSetup); a != nil {
			return a
		}
		if a := first(winExe, func(x ReleaseAsset) bool { return !isPortable(x) }); a != nil {
			return a
		}
		return &winExe[0]
	case "darwin":
		archPattern := "mac-x64"
		if arch == "arm64" {
			archPattern = "mac-arm64"
		}
		if a := first(assets, func(x ReleaseAsset) bool {
			return strings.Contains(x.Name, archPattern) && strings.HasSuffix(x.Name, ".dmg")
		}); a != nil {
			return a
		}
		return first(assets, func(x ReleaseAsset) bool { return strings.HasSuffix(x.Name, ".dmg") })
	case "linux":
		appImages := []ReleaseAsset{}
		debs := []ReleaseAsset{}
		for _, asset := range assets {
			if strings.HasSuffix(asset.Name, ".AppImage") {
				appImages = append(appImages, asset)
			}
			if strings.HasSuffix(asset.Name, ".deb") {
				debs = append(debs, asset)
			}
		}
		if looseForm {
			if len(appImages) > 0 {
				return &appImages[0]
			}
			if len(debs) > 0 {
				return &debs[0]
			}
			return nil
		}
		if len(debs) > 0 {
			return &debs[0]
		}
		if len(appImages) > 0 {
			return &appImages[0]
		}
	}
	return nil
}

// FindSuitableSingboxAsset：sing-box 核心资产选择。平台或架构不支持时返回 nil，
// 绝不任意挑选一个核心。
func FindSuitableSingboxAsset(assets []ReleaseAsset, platform, arch string) *ReleaseAsset {
	keyword := ""
	ext := ""
	switch platform {
	case "win32":
		keyword, ext = "windows", ".zip"
	case "darwin":
		keyword, ext = "darwin", ".tar.gz"
	case "linux":
		keyword, ext = "linux", ".tar.gz"
	}
	archKeyword := ""
	switch arch {
	case "x64":
		archKeyword = "amd64"
	case "arm64":
		archKeyword = "arm64"
	}
	if keyword == "" || archKeyword == "" {
		return nil
	}
	filtered := []ReleaseAsset{}
	for _, asset := range assets {
		name := strings.ToLower(asset.Name)
		if strings.Contains(name, keyword) && strings.Contains(name, archKeyword) &&
			(strings.HasSuffix(asset.Name, ext) || strings.HasSuffix(asset.Name, ".zip")) {
			filtered = append(filtered, asset)
		}
	}
	if len(filtered) == 0 {
		return nil
	}
	for i := range filtered {
		name := strings.ToLower(filtered[i].Name)
		if strings.Contains(name, "with-naive") || strings.Contains(name, "full") {
			return &filtered[i]
		}
	}
	for i := range filtered {
		if !strings.Contains(strings.ToLower(filtered[i].Name), "legacy") {
			return &filtered[i]
		}
	}
	return &filtered[0]
}
