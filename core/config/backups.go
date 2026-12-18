package config

import (
	"encoding/json"
	"errors"
	"fmt"
)

// ---- portable-backups.ts 移植：一次性导入内容留在内存直至 apply；调用方拿不到任意文件路径 ----

// CanceledResult 控制流结果（非错误）：用户主动取消。
const CanceledResult = "cancelled"

// BackupDocumentHost 宿主机文档选择/信息接口。
type BackupDocumentHost interface {
	ExportDocument(name, content string) (canceled bool, err error)
	ImportDocument() (canceled bool, content string, err error)
	ClientInfo() (appVersion, platform string, err error)
}

type PortableBackups struct {
	config     *ConfigRepository
	operations *PortableConfigOperations
	host       BackupDocumentHost
	picked     bool
	token      string
	parsed     map[string]any
	platform   string
}

func NewPortableBackups(config *ConfigRepository, operations *PortableConfigOperations, host BackupDocumentHost) *PortableBackups {
	return &PortableBackups{config: config, operations: operations, host: host}
}

// ExportResult 导出结果。Success=false 时 Error 为控制流常量（cancelled）。
type ExportResult struct {
	Success bool   `json:"success"`
	Error   string `json:"error,omitempty"`
}

func (b *PortableBackups) categories(value any) ([]string, error) {
	arr, ok := value.([]any)
	if !ok || len(arr) == 0 {
		return nil, errors.New("无效备份分类")
	}
	seen := map[string]bool{}
	out := []string{}
	for _, x := range arr {
		s, ok := x.(string)
		if !ok || !isBackupCategory(s) {
			return nil, errors.New("无效备份分类")
		}
		if !seen[s] {
			seen[s] = true
			out = append(out, s)
		}
	}
	return out, nil
}

// Export：导出选中类（缺省全选）经系统选择器，不带本地 API 密钥。
func (b *PortableBackups) Export(categories []string) (ExportResult, error) {
	var selected []string
	if len(categories) == 0 {
		selected = append([]string{}, BackupCategories...)
	} else {
		sel, err := b.categories(stringsToAny(categories))
		if err != nil {
			return ExportResult{}, err
		}
		selected = sel
	}
	appVersion, platform, err := b.host.ClientInfo()
	if err != nil {
		return ExportResult{}, err
	}
	config, err := b.config.Read()
	if err != nil {
		return ExportResult{}, err
	}
	document := map[string]any{
		"version":    "1.0",
		"appVersion": appVersion,
		"platform":   platform,
		"exportedAt": nowISO(),
		"config":     PickCategories(config, selected),
	}
	raw, err := json.MarshalIndent(document, "", "  ")
	if err != nil {
		return ExportResult{}, err
	}
	name := fmt.Sprintf("shadowvpn-backup-%s.json", nowISO()[:10])
	canceled, err := b.host.ExportDocument(name, string(raw))
	if err != nil {
		return ExportResult{}, err
	}
	if canceled {
		return ExportResult{Success: false, Error: CanceledResult}, nil
	}
	return ExportResult{Success: true}, nil
}

// PickResult 选择结果：token 作一次性凭据 + 可用类与计数。
type PickResult struct {
	Canceled  bool           `json:"canceled"`
	Token     string         `json:"filePath,omitempty"`
	Available []string       `json:"available,omitempty"`
	Counts    map[string]int `json:"counts,omitempty"`
}

// Pick：选择只预览；内容留在内存直至 apply。
func (b *PortableBackups) Pick() (PickResult, error) {
	b.picked = false
	b.token = ""
	b.parsed = nil
	canceled, content, err := b.host.ImportDocument()
	if err != nil {
		return PickResult{}, err
	}
	if canceled {
		return PickResult{Canceled: true}, nil
	}
	if len(content) > 16*1024*1024 {
		return PickResult{}, errors.New("无效备份文件")
	}
	config, platform, errCode := ParseBackupContent(content)
	if errCode != "" {
		return PickResult{}, errors.New("无法识别备份文件")
	}
	available := DetectCategories(config)
	token := randomUUID()
	b.picked = true
	b.token = token
	b.parsed = config
	b.platform = platform
	counts := map[string]int{}
	for _, cat := range available {
		counts[cat] = CountCategory(config, cat)
	}
	return PickResult{Canceled: false, Token: token, Available: available, Counts: counts}, nil
}

// ApplyResult apply 结果。
type ApplyResult struct {
	Success bool           `json:"success"`
	Info    map[string]any `json:"info,omitempty"`
	Skipped []string       `json:"skipped,omitempty"`
}

// Apply：一次性应用（token 即焚）。
func (b *PortableBackups) Apply(token string, categories any) (ApplyResult, error) {
	if !b.picked || token != b.token {
		return ApplyResult{}, errors.New("请重新选择备份文件")
	}
	selected, err := b.categories(categories)
	if err != nil {
		return ApplyResult{}, err
	}
	imported := b.parsed
	platform := b.platform
	b.picked = false
	b.token = ""
	b.parsed = nil
	_, hostPlatform, err := b.host.ClientInfo()
	if err != nil {
		return ApplyResult{}, err
	}
	current, err := b.config.Read()
	if err != nil {
		return ApplyResult{}, err
	}
	merged, skipped := MergeCategories(current, imported, selected)
	disabled := 0
	inSel := false
	for _, c := range selected {
		if c == "customRules" {
			inSel = true
		}
	}
	if inSel {
		bp := platform
		if bp == "" {
			bp = "unknown"
		}
		disabled = SanitizeCrossPlatformRules(merged, bp, hostPlatform)
	}
	if err := b.operations.Save(merged); err != nil {
		return ApplyResult{}, err
	}
	after, err := b.config.Read()
	if err != nil {
		return ApplyResult{}, err
	}
	return ApplyResult{Success: true, Info: BuildBackupInfo(after, disabled), Skipped: skipped}, nil
}

// Info：当前配置备份统计。
func (b *PortableBackups) Info() (map[string]any, error) {
	config, err := b.config.Read()
	if err != nil {
		return nil, err
	}
	return BuildBackupInfo(config, 0), nil
}

func (b *PortableBackups) Close() {
	b.picked = false
	b.token = ""
	b.parsed = nil
}
