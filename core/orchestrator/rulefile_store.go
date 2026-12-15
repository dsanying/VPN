package orchestrator

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strings"
)

var customRuleOrphanRe = regexp.MustCompile(`^custom-rule-.+\.json(?:(?:\.[^.]+)*\.tmp)?$`)

// IsCustomRuleOrphanFile：TS isCustomRuleOrphanFile。裸 custom-rule-*.json 与任意中间段的 .tmp 残留都算。
func IsCustomRuleOrphanFile(name string) bool {
	return customRuleOrphanRe.MatchString(name)
}

// FSRuleFileStore 是外化自定义规则文件的生产实现：启动期落盘 + 孤儿清扫 + 运行期原子热更。
// 它同时实现 RuleFileSyncer 与 CustomRuleFilePreparer。
type FSRuleFileStore struct {
	Dir string
}

func (s *FSRuleFileStore) filename(name string) string {
	clean := filepath.Clean(name)
	if clean != name || strings.Contains(clean, string(filepath.Separator)) || name == "." || name == ".." {
		// customRuleFileBase 正常不会产路径分隔符；异常 id 走 sha1，也不会。这里只做纵深防御。
		return filepath.Join(s.Dir, filepath.Base(name))
	}
	return filepath.Join(s.Dir, name)
}

func expectedFileMap(entries []customRuleFileEntry) map[string]string {
	out := make(map[string]string, len(entries))
	for _, entry := range entries {
		out[entry.Name] = entry.Content
	}
	return out
}

// PrepareCustomRuleFiles：TS writeCustomRuleFiles。单文件失败删旧副本（防内核消费陈旧值）并继续；
// 返回聚合错误供编排记录/回退，调用方不因它中断 start。
func (s *FSRuleFileStore) PrepareCustomRuleFiles(ctx context.Context, config *Config) error {
	if s == nil || s.Dir == "" {
		return errors.New("custom rule dir 未配置")
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	if err := os.MkdirAll(s.Dir, 0o755); err != nil {
		return err
	}
	entries := expectedCustomRuleFiles(config)
	expected := expectedFileMap(entries)
	var errs []error

	if existing, err := os.ReadDir(s.Dir); err == nil {
		for _, item := range existing {
			name := item.Name()
			if item.Type().IsRegular() && IsCustomRuleOrphanFile(name) && !expectedExists(expected, name) {
				_ = os.Remove(filepath.Join(s.Dir, name))
			}
		}
	}

	for _, entry := range entries {
		if err := ctx.Err(); err != nil {
			return err
		}
		path := s.filename(entry.Name)
		if cur, err := os.ReadFile(path); err == nil && string(cur) == entry.Content {
			continue
		}
		if err := writeFileAtomic(path, []byte(entry.Content), 0o644); err != nil {
			_ = os.Remove(path) // 缺文件让生成器 inline 降级，绝不消费陈旧值
			errs = append(errs, fmt.Errorf("%s: %w", entry.Name, err))
		}
	}
	return errors.Join(errs...)
}

func expectedExists(expected map[string]string, name string) bool {
	_, ok := expected[name]
	return ok
}

// CustomRuleFilesPresent 读取目录中当前存在的 custom-rule-*.json 文件名集合，供 desktop Host.CustomRuleFiles 注入。
// 读取失败按空集（与 TS existsSync 单项判定同义：缺文件即 inline 降级）。
func CustomRuleFilesPresent(dir string) map[string]bool {
	out := map[string]bool{}
	items, err := os.ReadDir(dir)
	if err != nil {
		return out
	}
	for _, item := range items {
		if item.Type().IsRegular() && IsCustomRuleOrphanFile(item.Name()) && !strings.HasSuffix(item.Name(), ".tmp") {
			out[item.Name()] = true
		}
	}
	return out
}

// SyncCustomRuleFiles：TS syncCustomRuleFiles——只原子替换内容变化的期望文件，绝不删文件。
func (s *FSRuleFileStore) SyncCustomRuleFiles(ctx context.Context, config *Config) error {
	if s == nil || s.Dir == "" {
		return errors.New("custom rule dir 未配置")
	}
	for _, entry := range expectedCustomRuleFiles(config) {
		if err := ctx.Err(); err != nil {
			return err
		}
		path := s.filename(entry.Name)
		if cur, err := os.ReadFile(path); err == nil && string(cur) == entry.Content {
			continue
		}
		if err := writeFileAtomic(path, []byte(entry.Content), 0o644); err != nil {
			return fmt.Errorf("%s: %w", entry.Name, err)
		}
	}
	return nil
}

func writeFileAtomic(path string, data []byte, perm os.FileMode) error {
	dir := filepath.Dir(path)
	base := filepath.Base(path)
	tmp, err := os.CreateTemp(dir, base+".*.tmp")
	if err != nil {
		return err
	}
	tmpName := tmp.Name()
	ok := false
	defer func() {
		if !ok {
			_ = os.Remove(tmpName)
		}
	}()
	if _, err := tmp.Write(data); err != nil {
		_ = tmp.Close()
		return err
	}
	if err := tmp.Chmod(perm); err != nil {
		_ = tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	if err := os.Rename(tmpName, path); err != nil {
		return err
	}
	ok = true
	return nil
}
