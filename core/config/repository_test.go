package config

import (
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"sync"
	"testing"
)

// ---- config-repository.test.ts / portable-config-operations.test.ts 行为等价移植 ----

type memStore struct {
	mu        sync.Mutex
	content   string
	found     bool
	writes    int
	failNext  error
	readHook  func() (string, bool)
	writeHook func()
}

func (s *memStore) ReadDocument(name string) (string, bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.readHook != nil {
		c, f := s.readHook()
		return c, f, nil
	}
	return s.content, s.found, nil
}

func (s *memStore) WriteDocument(name, content string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.failNext != nil {
		err := s.failNext
		s.failNext = nil
		return err
	}
	if s.writeHook != nil {
		s.writeHook()
	}
	s.content = content
	s.found = true
	s.writes++
	return nil
}

func (s *memStore) persisted() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.content
}

func (s *memStore) writeCount() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.writes
}

type codedError struct {
	msg  string
	code string
}

func (e *codedError) Error() string     { return e.msg }
func (e *codedError) ErrorCode() string { return e.code }

func setupRepo(t *testing.T, content string) (*memStore, func() *ConfigRepository) {
	t.Helper()
	store := &memStore{}
	if content != "" {
		store.content = content
		store.found = true
	}
	seed := func() map[string]any { return CreateDefaultConfig("0123456789abcdef0123456789abcdef") }
	repo := func() *ConfigRepository {
		return NewConfigRepository(store, seed, func(c map[string]any) { ClearRetiredConfigData(c) }, nil)
	}
	return store, repo
}

func decodeDoc(t *testing.T, raw string) map[string]any {
	t.Helper()
	var doc map[string]any
	if err := json.Unmarshal([]byte(raw), &doc); err != nil {
		t.Fatalf("持久化文档解码失败: %v", err)
	}
	return doc
}

func TestParallelFirstReadsOneInstallation(t *testing.T) {
	store, repo := setupRepo(t, "")
	r := repo()
	type result struct {
		cfg map[string]any
		err error
	}
	results := make([]result, 2)
	var wg sync.WaitGroup
	for i := range results {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			cfg, err := r.Read()
			results[i] = result{cfg, err}
		}(i)
	}
	wg.Wait()
	for _, res := range results {
		if res.err != nil {
			t.Fatalf("read 失败: %v", res.err)
		}
	}
	one, two := results[0].cfg, results[1].cfg
	one["language"] = "en-US"
	if two["language"] != "auto" {
		t.Error("拷贝间互相污染")
	}
	if store.writeCount() != 1 {
		t.Errorf("写入次数 %d != 1", store.writeCount())
	}
	again, err := repo().Read()
	if err != nil {
		t.Fatal(err)
	}
	if again["language"] != "auto" {
		t.Error("重开后语言不保")
	}
}

func TestConcurrentChangesPreserveBothEdits(t *testing.T) {
	_, repo := setupRepo(t, "")
	r := repo()
	var wg sync.WaitGroup
	wg.Add(2)
	go func() {
		defer wg.Done()
		r.Update(func(draft map[string]any) (map[string]any, error) {
			draft["autoConnect"] = true
			return nil, nil
		})
	}()
	go func() {
		defer wg.Done()
		r.Update(func(draft map[string]any) (map[string]any, error) {
			draft["proxyMode"] = "smart"
			return nil, nil
		})
	}()
	wg.Wait()
	cfg, err := repo().Read()
	if err != nil {
		t.Fatal(err)
	}
	if cfg["autoConnect"] != true || cfg["proxyMode"] != "smart" {
		t.Errorf("两处编辑未同时保留: %v %v", cfg["autoConnect"], cfg["proxyMode"])
	}
}

func TestFailedWritePreservesDataAndRecovers(t *testing.T) {
	store, repo := setupRepo(t, "")
	r := repo()
	if _, err := r.Read(); err != nil {
		t.Fatal(err)
	}
	listened := 0
	r.Subscribe(func(config map[string]any) { listened++ })
	store.mu.Lock()
	store.failNext = errors.New("disk full")
	store.mu.Unlock()
	_, err := r.Update(func(draft map[string]any) (map[string]any, error) {
		draft["autoConnect"] = true
		return nil, nil
	})
	if err == nil || err.Error() != "disk full" {
		t.Fatalf("期望 disk full, got %v", err)
	}
	if listened != 0 {
		t.Error("写失败不应发布监听")
	}
	again, err := repo().Read()
	if err != nil {
		t.Fatal(err)
	}
	if again["autoConnect"] != false {
		t.Error("写失败后数据不应变更")
	}
	if _, err := r.Update(func(draft map[string]any) (map[string]any, error) {
		draft["autoConnect"] = true
		return nil, nil
	}); err != nil {
		t.Fatal(err)
	}
	if listened != 1 {
		t.Errorf("恢复后监听次数 %d != 1", listened)
	}
	again, _ = repo().Read()
	if again["autoConnect"] != true {
		t.Error("恢复后写未生效")
	}
}

func TestInvalidOrFutureSchemaNeverOverwritten(t *testing.T) {
	for _, content := range []string{
		"{",
		mustJSON(map[string]any{"schema": 99, "value": map[string]any{}}),
		mustJSON(map[string]any{"schema": 1, "value": map[string]any{}}),
	} {
		store, repo := setupRepo(t, content)
		if _, err := repo().Read(); err == nil {
			t.Errorf("%s: 期望错误", content)
		}
		if store.writeCount() != 0 {
			t.Errorf("%s: 不应写入", content)
		}
		if store.persisted() != content {
			t.Errorf("%s: 原内容被覆盖", content)
		}
	}
}

func mustJSON(v any) string {
	raw, err := json.Marshal(v)
	if err != nil {
		panic(err)
	}
	return string(raw)
}

func TestMigrationRemovesRetiredKeepsUnknown(t *testing.T) {
	config := CreateDefaultConfig("fake-secret")
	config["logLevel"] = "debug"
	config["vendorField"] = map[string]any{"enabled": true}
	_, repo := setupRepo(t, mustJSON(map[string]any{"schema": 1, "value": config}))
	r := repo()
	cfg, err := r.Read()
	if err != nil {
		t.Fatal(err)
	}
	if _, present := cfg["logLevel"]; present {
		t.Error("logLevel 应被退役清理")
	}
	again, err := repo().Read()
	if err != nil {
		t.Fatal(err)
	}
	vf, ok := again["vendorField"].(map[string]any)
	if !ok || vf["enabled"] != true {
		t.Error("未知供应商字段应保留")
	}
}

func TestRejectDanglingSelectionAndUnsubscribe(t *testing.T) {
	store, repo := setupRepo(t, "")
	r := repo()
	if _, err := r.Read(); err != nil {
		t.Fatal(err)
	}
	writesBefore := store.writeCount()
	_, err := r.Update(func(draft map[string]any) (map[string]any, error) {
		draft["selectedServerId"] = "deleted"
		return nil, nil
	})
	if err == nil || !strings.Contains(err.Error(), "Selected server") {
		t.Errorf("期望 Selected server 错误, got %v", err)
	}
	_, err = r.Update(func(draft map[string]any) (map[string]any, error) {
		draft["proxyMode"] = "invalid"
		return nil, nil
	})
	if err == nil || !strings.Contains(err.Error(), "routing mode") {
		t.Errorf("期望 routing mode 错误, got %v", err)
	}
	if store.writeCount() != writesBefore {
		t.Error("校验失败不应写盘")
	}
	first, second := 0, 0
	unsub := r.Subscribe(func(config map[string]any) { first++ })
	unsub()
	r.Subscribe(func(config map[string]any) { second++ })
	if _, err := r.Update(func(draft map[string]any) (map[string]any, error) {
		draft["language"] = "en-US"
		return nil, nil
	}); err != nil {
		t.Fatal(err)
	}
	if first != 0 {
		t.Error("已退订监听不应收到")
	}
	if second != 1 {
		t.Errorf("在订监听次数 %d != 1", second)
	}
}

func TestDirectSelectionSurvivesReopen(t *testing.T) {
	_, repo := setupRepo(t, "")
	r := repo()
	if _, err := r.Update(func(draft map[string]any) (map[string]any, error) {
		draft["selectedServerId"] = "__direct__"
		return nil, nil
	}); err != nil {
		t.Fatal(err)
	}
	again, err := repo().Read()
	if err != nil {
		t.Fatal(err)
	}
	if again["selectedServerId"] != "__direct__" {
		t.Error("直连哨兵未存活")
	}
	cur, err := r.Read()
	if err != nil {
		t.Fatal(err)
	}
	if servers, _ := cur["servers"].([]any); len(servers) != 0 {
		t.Error("不应出现假节点")
	}
}

func TestPortMigrationDurable(t *testing.T) {
	config := CreateDefaultConfig("fake-secret")
	delete(config, "mixedPort")
	config["httpPort"] = float64(4567)
	config["socksPort"] = float64(4568)
	config["remoteInstances"] = []any{map[string]any{"secret": "fictional-secret"}}
	store, repo := setupRepo(t, mustJSON(map[string]any{"schema": 1, "value": config}))
	cfg, err := repo().Read()
	if err != nil {
		t.Fatal(err)
	}
	if cfg["mixedPort"] != float64(4567) {
		t.Errorf("mixedPort %v != 4567", cfg["mixedPort"])
	}
	for _, key := range []string{"httpPort", "socksPort", "remoteInstances"} {
		if _, present := cfg[key]; present {
			t.Errorf("%s 应被清除", key)
		}
	}
	if store.writeCount() != 1 {
		t.Errorf("写入 %d != 1", store.writeCount())
	}
	again, err := repo().Read()
	if err != nil {
		t.Fatal(err)
	}
	if again["mixedPort"] != float64(4567) {
		t.Error("重开后 mixedPort 未保持")
	}
	if store.writeCount() != 1 {
		t.Error("重开不应重复迁移写入")
	}
}

func TestValidationFailureKeepsDatabaseContent(t *testing.T) {
	store, repo := setupRepo(t, "")
	r := repo()
	if _, err := r.Read(); err != nil {
		t.Fatal(err)
	}
	before := store.persisted()
	writesBefore := store.writeCount()
	_, err := r.Update(func(draft map[string]any) (map[string]any, error) {
		draft["autoConnect"] = "invalid"
		return nil, nil
	})
	if err == nil || err.Error() != "autoConnect must be a boolean" {
		t.Errorf("期望 autoConnect 布尔错误, got %v", err)
	}
	if store.writeCount() != writesBefore {
		t.Error("校验失败不应写盘")
	}
	if store.persisted() != before {
		t.Error("数据库内容被替换")
	}
	cfg, err := r.Read()
	if err != nil {
		t.Fatal(err)
	}
	if cfg["autoConnect"] != false {
		t.Error("内存缓存被污染")
	}
}

func TestWriteConflictInvalidatesCache(t *testing.T) {
	store, repo := setupRepo(t, "")
	r := repo()
	initial, err := r.Read()
	if err != nil {
		t.Fatal(err)
	}
	changes := 0
	r.Subscribe(func(config map[string]any) { changes++ })
	external := cloneMap(initial)
	external["language"] = "en-US"
	store.mu.Lock()
	store.readHook = func() (string, bool) {
		return mustJSON(map[string]any{"schema": 1, "value": external}), true
	}
	store.failNext = &codedError{msg: "configuration conflict", code: "CONFIG_WRITE_CONFLICT"}
	store.mu.Unlock()
	_, err = r.Update(func(draft map[string]any) (map[string]any, error) {
		draft["autoConnect"] = true
		return nil, nil
	})
	if err == nil || !strings.Contains(err.Error(), "conflict") {
		t.Fatalf("期望 conflict 错误, got %v", err)
	}
	if changes != 0 {
		t.Error("冲突写不应发布")
	}
	cfg, err := r.Read()
	if err != nil {
		t.Fatal(err)
	}
	if cfg["language"] != "en-US" || cfg["autoConnect"] != false {
		t.Error("冲突后应重读已提交配置")
	}
	store.mu.Lock()
	store.readHook = nil
	store.mu.Unlock()
	if _, err := r.Update(func(draft map[string]any) (map[string]any, error) {
		draft["autoConnect"] = true
		return nil, nil
	}); err != nil {
		t.Fatal(err)
	}
	cfg, _ = r.Read()
	if cfg["language"] != "en-US" || cfg["autoConnect"] != true {
		t.Error("恢复后状态错误")
	}
}

func TestRetiredSchedulerRemovedDurably(t *testing.T) {
	initial := CreateDefaultConfig("0123456789abcdef0123456789abcdef")
	initial["autoUpdateCore"] = false
	store, repo := setupRepo(t, mustJSON(map[string]any{"schema": 1, "value": initial}))
	r := repo()
	cfg, err := r.Read()
	if err != nil {
		t.Fatal(err)
	}
	if _, present := cfg["autoUpdateCore"]; present {
		t.Error("autoUpdateCore 应被清除")
	}
	doc := decodeDoc(t, store.persisted())
	value := doc["value"].(map[string]any)
	if _, present := value["autoUpdateCore"]; present {
		t.Error("落盘仍含 autoUpdateCore")
	}
	if _, err := r.Update(func(draft map[string]any) (map[string]any, error) {
		draft["autoUpdateCore"] = true
		return nil, nil
	}); err != nil {
		t.Fatal(err)
	}
	again, err := repo().Read()
	if err != nil {
		t.Fatal(err)
	}
	if _, present := again["autoUpdateCore"]; present {
		t.Error("保存路径未清除 autoUpdateCore")
	}
	doc = decodeDoc(t, store.persisted())
	if _, present := doc["value"].(map[string]any)["autoUpdateCore"]; present {
		t.Error("落盘仍含 autoUpdateCore（保存后）")
	}
}

// ---- portable-config-operations.test.ts ----

type recordingEffects struct {
	mu            sync.Mutex
	saved         int
	removedServer []string
	removedSub    []string
}

func (e *recordingEffects) Saved(previous, next map[string]any) error {
	e.mu.Lock()
	e.saved++
	e.mu.Unlock()
	return nil
}

func (e *recordingEffects) RemoveServer(server map[string]any) error {
	e.mu.Lock()
	id, _ := server["id"].(string)
	e.removedServer = append(e.removedServer, id)
	e.mu.Unlock()
	return nil
}

func (e *recordingEffects) RemoveSubscription(id string) {
	e.mu.Lock()
	e.removedSub = append(e.removedSub, id)
	e.mu.Unlock()
}

func fixtureOps(t *testing.T) (*memStore, *ConfigRepository, *recordingEffects, *PortableConfigOperations) {
	t.Helper()
	store := &memStore{}
	repository := NewConfigRepository(store,
		func() map[string]any { return CreateDefaultConfig("fixture") },
		func(map[string]any) {}, nil)
	effects := &recordingEffects{}
	return store, repository, effects, NewPortableConfigOperations(repository, effects)
}

var fixtureNode = map[string]any{
	"name":     "Fixture",
	"protocol": "vless",
	"address":  "example.com",
	"port":     float64(443),
	"uuid":     "00000000-0000-4000-8000-000000000001",
}

func TestBulkImportsFreshIdentities(t *testing.T) {
	_, repository, effects, operations := fixtureOps(t)
	foreign := cloneMap(fixtureNode)
	foreign["subscriptionId"] = "foreign"
	added, err := operations.AddServers([]map[string]any{foreign, cloneMap(fixtureNode)})
	if err != nil {
		t.Fatal(err)
	}
	if len(added) != 2 {
		t.Fatalf("added %d != 2", len(added))
	}
	ids := map[string]bool{}
	for _, node := range added {
		ids[node["id"].(string)] = true
		if _, present := node["subscriptionId"]; present {
			t.Error("外来归属未剥除")
		}
	}
	if len(ids) != 2 {
		t.Error("id 未重新生成")
	}
	cfg, err := repository.Read()
	if err != nil {
		t.Fatal(err)
	}
	servers, _ := cfg["servers"].([]any)
	if len(servers) != 2 {
		t.Error("节点未入库")
	}
	if effects.saved != 1 {
		t.Errorf("saved %d != 1", effects.saved)
	}
}

func TestDeleteSelectedFallsBackDirect(t *testing.T) {
	_, repository, effects, operations := fixtureOps(t)
	added, err := operations.AddServers([]map[string]any{cloneMap(fixtureNode)})
	if err != nil {
		t.Fatal(err)
	}
	id := added[0]["id"].(string)
	if err := operations.SwitchServer(id); err != nil {
		t.Fatal(err)
	}
	rule, err := operations.AddRule(map[string]any{
		"type":           "domainSuffix",
		"values":         []any{"example.com"},
		"enabled":        true,
		"action":         "proxy",
		"targetServerId": id,
	})
	if err != nil {
		t.Fatal(err)
	}
	_ = rule
	if _, err := operations.DeleteServers([]string{id}, "missing"); err != nil {
		t.Fatal(err)
	}
	cfg, err := repository.Read()
	if err != nil {
		t.Fatal(err)
	}
	if cfg["selectedServerId"] != DirectServerID {
		t.Errorf("选中未回落 direct: %v", cfg["selectedServerId"])
	}
	rules, _ := cfg["customRules"].([]any)
	if len(rules) != 1 {
		t.Fatal("规则丢失")
	}
	ruleAfter := rules[0].(map[string]any)
	if ruleAfter["enabled"] != false {
		t.Error("悬空规则未禁用")
	}
	if _, present := ruleAfter["targetServerId"]; present {
		t.Error("悬空规则目标未清除")
	}
	if len(effects.removedServer) != 1 || effects.removedServer[0] != id {
		t.Errorf("removeServer 副作用缺失: %v", effects.removedServer)
	}
}

func TestFailedStorageNoSideEffects(t *testing.T) {
	store, repository, effects, operations := fixtureOps(t)
	if _, err := repository.Read(); err != nil {
		t.Fatal(err)
	}
	store.mu.Lock()
	store.failNext = errors.New("database unavailable")
	store.mu.Unlock()
	_, err := operations.AddServers([]map[string]any{cloneMap(fixtureNode)})
	if err == nil || err.Error() != "database unavailable" {
		t.Fatalf("期望 database unavailable, got %v", err)
	}
	if effects.saved != 0 {
		t.Error("失败不应触发 saved")
	}
	if len(effects.removedServer) != 0 {
		t.Error("失败不应触发 removeServer")
	}
	cfg, err := repository.Read()
	if err != nil {
		t.Fatal(err)
	}
	if servers, _ := cfg["servers"].([]any); len(servers) != 0 {
		t.Error("失败写入不应生效")
	}
}

func TestInvalidReorderPreservesRules(t *testing.T) {
	_, repository, effects, operations := fixtureOps(t)
	rule, err := operations.AddRule(map[string]any{
		"type":    "domainSuffix",
		"values":  []any{"example.com"},
		"enabled": true,
		"action":  "direct",
	})
	if err != nil {
		t.Fatal(err)
	}
	effects.mu.Lock()
	effects.saved = 0
	effects.mu.Unlock()
	if err := operations.ReorderRules([]string{"missing"}); err == nil {
		t.Error("非法重排应报错")
	}
	ruleID := rule["id"].(string)
	if err := operations.ReorderRules([]string{ruleID}); err != nil {
		t.Fatal(err)
	}
	cfg, err := repository.Read()
	if err != nil {
		t.Fatal(err)
	}
	rules, _ := cfg["customRules"].([]any)
	if len(rules) != 1 || rules[0].(map[string]any)["id"] != ruleID {
		t.Error("规则未保持")
	}
	if effects.saved != 0 {
		t.Error("无变化重排不应触发 saved")
	}
}

func TestSubscriptionLinkChangeDropsConditionalCache(t *testing.T) {
	_, repository, _, operations := fixtureOps(t)
	sub, err := operations.AddSubscription(map[string]any{
		"name":       "Fixture",
		"url":        "https://example.com/first",
		"autoUpdate": true,
		"etag":       "old",
	})
	if err != nil {
		t.Fatal(err)
	}
	incoming := cloneMap(sub)
	incoming["url"] = "https://example.com/second"
	incoming["createdAt"] = "invalid"
	incoming["lastModified"] = "old"
	if err := operations.UpdateSubscription(incoming); err != nil {
		t.Fatal(err)
	}
	cfg, err := repository.Read()
	if err != nil {
		t.Fatal(err)
	}
	subs, _ := cfg["subscriptions"].([]any)
	if len(subs) != 1 {
		t.Fatal("订阅丢失")
	}
	stored := subs[0].(map[string]any)
	if stored["createdAt"] != sub["createdAt"] {
		t.Error("createdAt 未以库存为准")
	}
	if stored["url"] != "https://example.com/second" {
		t.Error("url 未更新")
	}
	if _, present := stored["etag"]; present {
		t.Error("etag 未清除")
	}
	if _, present := stored["lastModified"]; present {
		t.Error("lastModified 未清除")
	}
}

var _ = fmt.Sprintf
