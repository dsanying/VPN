package business

import (
	"context"
	"errors"
	"testing"
)

type revisionHost struct {
	NativeHost
	documents map[string]string
	revisions map[string]string
}

func newRevisionHost() *revisionHost {
	return &revisionHost{documents: map[string]string{}, revisions: map[string]string{}}
}

func (h *revisionHost) ReadState(_ context.Context, name string) (string, bool, string, error) {
	content, found := h.documents[name]
	if !found {
		return "", false, "", nil
	}
	return content, true, h.revisions[name], nil
}

func (h *revisionHost) WriteState(_ context.Context, name, content, expectedRevision string) (string, error) {
	if expectedRevision != h.revisions[name] {
		return "", errors.New("CONFIG_WRITE_CONFLICT")
	}
	h.documents[name] = content
	revision := "r:" + name + ":" + content
	h.revisions[name] = revision
	return revision, nil
}

func TestStateDocumentStoreKeepsRevisionsPerDocument(t *testing.T) {
	host := newRevisionHost()
	store := &stateDocumentStore{host: host}

	if _, found, err := store.ReadDocument("config"); err != nil || found {
		t.Fatalf("初始读取应不存在: found=%v err=%v", found, err)
	}
	if err := store.WriteDocument("config", "first"); err != nil {
		t.Fatalf("首写 config 失败: %v", err)
	}
	// 读/写其他文档不得污染 config 的 CAS expectedRevision。
	if _, _, err := store.ReadDocument("logs"); err != nil {
		t.Fatalf("读 logs 失败: %v", err)
	}
	if err := store.WriteDocument("logs", "log-entry"); err != nil {
		t.Fatalf("写 logs 失败: %v", err)
	}
	content, found, err := store.ReadDocument("config")
	if err != nil || !found || content != "first" {
		t.Fatalf("config 回读失败: content=%q found=%v err=%v", content, found, err)
	}
	if _, _, err := store.ReadDocument("logs"); err != nil {
		t.Fatalf("读 logs 失败: %v", err)
	}
	if err := store.WriteDocument("config", "second"); err != nil {
		t.Fatalf("读其他文档后写 config 不应冲突: %v", err)
	}
	if host.documents["config"] != "second" || host.documents["logs"] != "log-entry" {
		t.Fatalf("文档内容不符: %#v", host.documents)
	}
}
