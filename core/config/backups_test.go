package config

import (
	"encoding/json"
	"strings"
	"testing"
)

// ---- portable-backups.test.ts 行为等价移植 ----

type fakeBackupHost struct {
	exportedName    string
	exportedContent string
	exportCalls     int
	exportCanceled  bool
	importContent   string
	importCanceled  bool
}

func (h *fakeBackupHost) ExportDocument(name, content string) (bool, error) {
	h.exportCalls++
	h.exportedName = name
	h.exportedContent = content
	return h.exportCanceled, nil
}

func (h *fakeBackupHost) ImportDocument() (bool, string, error) {
	return h.importCanceled, h.importContent, nil
}

func (h *fakeBackupHost) ClientInfo() (string, string, error) {
	return "0.1.0", "android", nil
}

func fixtureBackups(t *testing.T) (*ConfigRepository, *recordingEffects, *fakeBackupHost, *PortableBackups) {
	t.Helper()
	store := &memStore{}
	repo := NewConfigRepository(store,
		func() map[string]any { return CreateDefaultConfig("fictional-secret") },
		func(map[string]any) {}, nil)
	effects := &recordingEffects{}
	operations := NewPortableConfigOperations(repo, effects)
	host := &fakeBackupHost{
		importContent: string(mustJSONRaw(map[string]any{
			"version":  "1.0",
			"platform": "darwin",
			"config": map[string]any{
				"customRules": []any{
					map[string]any{
						"id":      "r1",
						"type":    "processPathRegex",
						"values":  []any{"^/Applications/Fictional.app/"},
						"action":  "direct",
						"enabled": true,
					},
				},
			},
		})),
	}
	return repo, effects, host, NewPortableBackups(repo, operations, host)
}

func mustJSONRaw(v any) []byte {
	raw, err := json.Marshal(v)
	if err != nil {
		panic(err)
	}
	return raw
}

func TestExportExcludesLocalSecrets(t *testing.T) {
	_, _, host, service := fixtureBackups(t)
	result, err := service.Export(nil)
	if err != nil {
		t.Fatal(err)
	}
	if !result.Success {
		t.Fatal("导出应成功")
	}
	if !strings.HasPrefix(host.exportedName, "shadowvpn-backup-") || !strings.HasSuffix(host.exportedName, ".json") {
		t.Errorf("文件名形态错误: %s", host.exportedName)
	}
	var document map[string]any
	if err := json.Unmarshal([]byte(host.exportedContent), &document); err != nil {
		t.Fatal(err)
	}
	if document["platform"] != "android" || document["version"] != "1.0" {
		t.Error("文档元数据错误")
	}
	config := document["config"].(map[string]any)
	if _, present := config["clashApiSecret"]; present {
		t.Error("clashApiSecret 不应进备份")
	}
	if strings.Contains(host.exportedContent, "fictional-secret") {
		t.Error("密钥明文不应出现在备份内容")
	}
}

func TestExportCancellationAndInvalidCategories(t *testing.T) {
	_, _, host, service := fixtureBackups(t)
	host.exportCanceled = true
	result, err := service.Export(nil)
	if err != nil {
		t.Fatal(err)
	}
	if result.Success || result.Error != "cancelled" {
		t.Errorf("取消应返回 cancelled: %+v", result)
	}
	host.exportCanceled = false
	if _, err := service.Export([]string{"unregistered"}); err == nil || !strings.Contains(err.Error(), "分类") {
		t.Errorf("非法分类应报错, got %v", err)
	}
	if host.exportCalls != 1 {
		t.Errorf("非法分类不应写文件: %d", host.exportCalls)
	}
}

func TestPickPreviewAndApplyOneShot(t *testing.T) {
	repo, effects, _, service := fixtureBackups(t)
	before, err := repo.Read()
	if err != nil {
		t.Fatal(err)
	}
	picked, err := service.Pick()
	if err != nil {
		t.Fatal(err)
	}
	if picked.Canceled {
		t.Fatal("不应取消")
	}
	if len(picked.Available) != 1 || picked.Available[0] != "customRules" {
		t.Errorf("available 错误: %v", picked.Available)
	}
	after, err := repo.Read()
	if err != nil {
		t.Fatal(err)
	}
	if !deepEqual(before, after) {
		t.Error("pick 不应改配置")
	}
	if effects.saved != 0 {
		t.Error("pick 不应触发 saved")
	}
	if _, err := service.Apply("/arbitrary/path", []any{"customRules"}); err == nil || !strings.Contains(err.Error(), "重新选择") {
		t.Errorf("任意路径应拒绝, got %v", err)
	}
	result, err := service.Apply(picked.Token, []any{"customRules"})
	if err != nil {
		t.Fatal(err)
	}
	if result.Info["crossPlatformDisabledRules"] != float64(1) {
		t.Errorf("跨平台禁用计数错误: %v", result.Info["crossPlatformDisabledRules"])
	}
	cfg, err := repo.Read()
	if err != nil {
		t.Fatal(err)
	}
	rules, _ := cfg["customRules"].([]any)
	if len(rules) != 1 || rules[0].(map[string]any)["enabled"] != false {
		t.Error("进程规则应被禁用导入")
	}
	if servers, _ := cfg["servers"].([]any); len(servers) != len(before["servers"].([]any)) {
		t.Error("未选类（节点）不应变化")
	}
	if effects.saved != 1 {
		t.Errorf("saved %d != 1", effects.saved)
	}
	// 一次性：token 已焚
	if _, err := service.Apply(picked.Token, []any{"customRules"}); err == nil || !strings.Contains(err.Error(), "重新选择") {
		t.Error("二次 apply 应拒绝")
	}
}

func TestInvalidBackupStructuresRejected(t *testing.T) {
	repo, _, host, service := fixtureBackups(t)
	before, err := repo.Read()
	if err != nil {
		t.Fatal(err)
	}
	for _, content := range []string{"null", "[]", `{"version":"1.0","config":[]}`, `{"servers":[null]}`} {
		host.importContent = content
		if _, err := service.Pick(); err == nil || !strings.Contains(err.Error(), "识别") {
			t.Errorf("%s: 应拒绝, got %v", content, err)
		}
		after, err := repo.Read()
		if err != nil {
			t.Fatal(err)
		}
		if !deepEqual(before, after) {
			t.Errorf("%s: 配置不应变化", content)
		}
	}
}

func TestLegacyFormatAndCrossPlatformOnly(t *testing.T) {
	config, platform, errCode := ParseBackupContent(`{"servers":[]}`)
	if errCode != "" {
		t.Fatalf("legacy 应可读: %s", errCode)
	}
	if platform != "" {
		t.Error("legacy 无平台")
	}
	if servers, _ := config["servers"].([]any); len(servers) != 0 {
		t.Error("legacy config 形态错误")
	}
	cross := crossConfigFixture()
	if n := SanitizeCrossPlatformRules(cross, "android", "android"); n != 0 {
		t.Error("同平台不应禁用")
	}
	cross = crossConfigFixture()
	if n := SanitizeCrossPlatformRules(cross, "android", "win32"); n != 1 {
		t.Errorf("跨平台应禁用 1 条, got %d", n)
	}
	if cross["customRules"].([]any)[0].(map[string]any)["enabled"] != false {
		t.Error("进程规则应禁用")
	}
	// enabled=false 的进程规则不重复计数
	if n := SanitizeCrossPlatformRules(crossConfigFixture(), "android", "win32"); n != 1 {
		t.Errorf("已禁用规则不计, got %d", n)
	}
}
