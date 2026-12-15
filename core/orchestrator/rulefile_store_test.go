package orchestrator

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
)

func ruleStoreConfig(t *testing.T, value string) *Config {
	t.Helper()
	return mustConfig(t, testConfig([]any{testServer("A", "1", nil)}, map[string]any{
		"selectedServerId": "A",
		"customRules": []any{func() map[string]any {
			r := extRule("r1", "A", []any{value})
			r["bypassFakeIP"] = true
			return r
		}()},
	}))
}

func TestFSRuleFileStorePrepareAndSync(t *testing.T) {
	dir := t.TempDir()
	store := &FSRuleFileStore{Dir: dir}
	ctx := context.Background()

	// 孤儿：裸 json、唯一后缀 tmp、非 custom-rule 文件。前两个清扫，第三个保留。
	for name, content := range map[string]string{
		"custom-rule-old.json":           "old",
		"custom-rule-r1.json.123.ab.tmp": "partial",
		"keep.txt":                       "keep",
	} {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
	}

	cfg := ruleStoreConfig(t, "example.com")
	if err := store.PrepareCustomRuleFiles(ctx, cfg); err != nil {
		t.Fatal(err)
	}
	present := CustomRuleFilesPresent(dir)
	if !present["custom-rule-r1.json"] || !present["custom-rule-r1.dns.json"] {
		t.Fatalf("present=%v", present)
	}
	if _, err := os.Stat(filepath.Join(dir, "custom-rule-old.json")); !os.IsNotExist(err) {
		t.Fatalf("orphan json not removed: %v", err)
	}
	if _, err := os.Stat(filepath.Join(dir, "custom-rule-r1.json.123.ab.tmp")); !os.IsNotExist(err) {
		t.Fatalf("orphan tmp not removed: %v", err)
	}
	if _, err := os.Stat(filepath.Join(dir, "keep.txt")); err != nil {
		t.Fatal("unrelated file must be preserved")
	}
	content, err := os.ReadFile(filepath.Join(dir, "custom-rule-r1.json"))
	if err != nil {
		t.Fatal(err)
	}
	var decoded struct {
		Version int              `json:"version"`
		Rules   []map[string]any `json:"rules"`
	}
	if err := json.Unmarshal(content, &decoded); err != nil {
		t.Fatalf("generated file is not JSON: %v\n%s", err, content)
	}
	if decoded.Version != 1 || len(decoded.Rules) != 1 {
		t.Fatalf("decoded=%+v", decoded)
	}

	// Sync 改值原子替换；sync 绝不删除此时已不在期望集的旧文件（孤儿清理由下次 start prepare 负责）。
	oldOrphan := filepath.Join(dir, "custom-rule-stale.json")
	if err := os.WriteFile(oldOrphan, []byte("stale"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := store.SyncCustomRuleFiles(ctx, ruleStoreConfig(t, "changed.example")); err != nil {
		t.Fatal(err)
	}
	updated, _ := os.ReadFile(filepath.Join(dir, "custom-rule-r1.json"))
	if string(updated) == string(content) {
		t.Fatal("sync did not update changed rule value")
	}
	if _, err := os.Stat(oldOrphan); err != nil {
		t.Fatal("sync must never delete orphan files")
	}
	if err := store.PrepareCustomRuleFiles(ctx, ruleStoreConfig(t, "changed.example")); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(oldOrphan); !os.IsNotExist(err) {
		t.Fatal("next startup prepare must reconcile orphan files")
	}
}

func TestRuleFilePreparerFailureDoesNotAbortStart(t *testing.T) {
	blocked := filepath.Join(t.TempDir(), "not-a-dir")
	if err := os.WriteFile(blocked, []byte("file"), 0o644); err != nil {
		t.Fatal(err)
	}
	store := &FSRuleFileStore{Dir: filepath.Join(blocked, "child")}
	orch, kernel, _, _ := newHarness(t)
	orch.opts.RuleFileSyncer = store
	orch.opts.RuleFilePreparer = store
	startHarness(t, orch, baseRuntimeConfig("A", false))
	if kernel.starts != 1 {
		t.Fatalf("starts=%d", kernel.starts)
	}
}
