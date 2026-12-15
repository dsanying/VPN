package business

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"sync"

	"github.com/dsanying/shadowvpn-core/config"
)

// ---- portable-release-checks.ts 移植：手动检查绝不在后台排队订阅同步/测速/连通性 ----

// UpdateItem：单渠道更新状态。
type UpdateItem struct {
	Kind    string `json:"kind"`   // software | core
	Status  string `json:"status"` // latest | ready | error | incompatible
	Version string `json:"version,omitempty"`
	Restart string `json:"restart,omitempty"`
	Error   string `json:"error,omitempty"`
}

// UpdateSnapshot：全局更新快照。
type UpdateSnapshot struct {
	Checking      bool         `json:"checking"`
	LastCheckedAt int64        `json:"lastCheckedAt"`
	Items         []UpdateItem `json:"items"`
}

// ReleasePorts：宿主端口。
type ReleasePorts struct {
	Store    config.DocumentStore
	Read     ReleaseRead
	Version  func(ctx context.Context) (appVersion, singBoxVersion string, err error)
	Prepare  func(ctx context.Context, options SoftwareUpdateOptions) (version string, verified bool, err error)
	Install  func(ctx context.Context) (installationRequested, permissionRequired bool, err error)
	Restored func(ctx context.Context) (version string, verified bool, found bool, err error)
	Changed  func(snapshot UpdateSnapshot)
}

const releaseDocument = "release-checks"

// ReleaseChecks：已存文本本身绝不授权安装程序。
type ReleaseChecks struct {
	ports ReleasePorts

	mu            sync.Mutex
	snapshot      UpdateSnapshot
	initialized   bool
	pending       bool
	pendingDone   chan struct{}
	pendingResult UpdateStatusResult
	pendingErr    error
	closed        bool
	cancel        context.CancelFunc
	ctx           context.Context
}

type UpdateStatusResult struct {
	GlobalUpdates UpdateSnapshot `json:"globalUpdates"`
	HasUpdate     bool           `json:"hasUpdate"`
}

func NewReleaseChecks(ports ReleasePorts) *ReleaseChecks {
	ctx, cancel := context.WithCancel(context.Background())
	return &ReleaseChecks{
		ports:    ports,
		cancel:   cancel,
		ctx:      ctx,
		snapshot: UpdateSnapshot{Checking: false, LastCheckedAt: 0, Items: []UpdateItem{}},
	}
}

func (c *ReleaseChecks) initialize(ctx context.Context) error {
	c.mu.Lock()
	if c.initialized {
		c.mu.Unlock()
		return nil
	}
	c.mu.Unlock()

	content, found, err := c.ports.Store.ReadDocument(releaseDocument)
	if err != nil {
		return err
	}
	var items []UpdateItem
	var lastCheckedAt int64
	if found {
		var saved map[string]any
		if json.Unmarshal([]byte(content), &saved) == nil && asNum(saved["schema"]) == 1 {
			if raw, ok := saved["lastCheckedAt"].(float64); ok {
				lastCheckedAt = int64(raw)
			}
			if rawItems, ok := saved["items"].([]any); ok {
				for _, raw := range rawItems {
					m, ok := asMap(raw)
					if !ok {
						continue
					}
					kind := asStr(m["kind"])
					status := asStr(m["status"])
					if kind != "software" && kind != "core" {
						continue
					}
					if status != "latest" && status != "error" && status != "incompatible" {
						continue
					}
					item := UpdateItem{Kind: kind, Status: status}
					if v, ok := m["version"].(string); ok {
						item.Version = v
					}
					if v, ok := m["error"].(string); ok {
						item.Error = v
					}
					items = append(items, item)
				}
			}
		}
	}
	c.mu.Lock()
	if items != nil {
		c.snapshot = UpdateSnapshot{Checking: false, LastCheckedAt: lastCheckedAt, Items: items}
	}
	c.mu.Unlock()

	// 恢复已验证的下载——仅原生 verified 事实可授权。
	if c.ports.Restored != nil {
		version, verified, restoredFound, err := c.ports.Restored(ctx)
		if err == nil && restoredFound && verified && strictDigitsVersionRe.MatchString(version) {
			c.mu.Lock()
			filtered := []UpdateItem{}
			for _, item := range c.snapshot.Items {
				if item.Kind != "software" {
					filtered = append(filtered, item)
				}
			}
			c.snapshot.Items = append(filtered, UpdateItem{
				Kind: "software", Status: "ready", Version: version, Restart: "software",
			})
			c.mu.Unlock()
		}
	}
	c.mu.Lock()
	c.initialized = true
	c.mu.Unlock()
	return nil
}

func (c *ReleaseChecks) status() UpdateStatusResult {
	snapshot := c.snapshot
	hasUpdate := false
	for _, item := range snapshot.Items {
		if item.Status == "ready" || item.Status == "incompatible" {
			hasUpdate = true
		}
	}
	return UpdateStatusResult{GlobalUpdates: snapshot, HasUpdate: hasUpdate}
}

// SavedStatus：读已存状态（初始化水合后）。
func (c *ReleaseChecks) SavedStatus(ctx context.Context) (UpdateStatusResult, error) {
	if err := c.initialize(ctx); err != nil {
		return UpdateStatusResult{}, err
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.status(), nil
}

// Check：手动检查（飞行去重）。
func (c *ReleaseChecks) Check(ctx context.Context) (UpdateStatusResult, error) {
	c.mu.Lock()
	if c.closed {
		c.mu.Unlock()
		return UpdateStatusResult{}, errors.New("Release checks are closed")
	}
	if c.pending {
		done := c.pendingDone
		c.mu.Unlock()
		<-done
		return c.pendingResult, c.pendingErr
	}
	c.pending = true
	c.pendingDone = make(chan struct{})
	done := c.pendingDone
	c.mu.Unlock()

	go func() {
		result, err := c.run()
		c.mu.Lock()
		c.pendingResult = result
		c.pendingErr = err
		c.pending = false
		c.mu.Unlock()
		close(done)
	}()

	<-done
	return c.pendingResult, c.pendingErr
}

func (c *ReleaseChecks) publish() {
	if c.ports.Changed != nil {
		c.mu.Lock()
		closed := c.closed
		snapshot := c.snapshot
		c.mu.Unlock()
		if !closed {
			c.ports.Changed(snapshot)
		}
	}
}

func (c *ReleaseChecks) assertOpen() error {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.closed {
		return errors.New("Release checks are closed")
	}
	return nil
}

func (c *ReleaseChecks) run() (UpdateStatusResult, error) {
	if err := c.initialize(c.ctx); err != nil {
		return UpdateStatusResult{}, err
	}
	if err := c.assertOpen(); err != nil {
		return UpdateStatusResult{}, err
	}
	c.mu.Lock()
	c.snapshot.Checking = true
	c.mu.Unlock()
	c.publish()
	defer func() {
		c.mu.Lock()
		if c.snapshot.Checking {
			c.snapshot.Checking = false
			c.mu.Unlock()
			c.publish()
		} else {
			c.mu.Unlock()
		}
	}()

	appVersion, singBoxVersion, err := c.ports.Version(c.ctx)
	if err != nil {
		return UpdateStatusResult{}, err
	}

	readRelease := func(ctx context.Context, rawURL, accept string) (*ReleaseResponse, error) {
		if err := c.assertOpen(); err != nil {
			return nil, err
		}
		return c.ports.Read(ctx, rawURL, accept)
	}

	software := func() UpdateItem {
		fail := func() UpdateItem {
			return UpdateItem{Kind: "software", Status: "error", Error: "软件更新检查或安装包验证失败"}
		}
		releases, err := FetchPublisherReleases(c.ctx, "dsanying/VPN", readRelease)
		if err != nil || c.assertOpen() != nil {
			return fail()
		}
		var stable []PublisherRelease
		for _, release := range releases {
			if !release.Draft && !release.Prerelease {
				stable = append(stable, release)
			}
		}
		if len(stable) == 0 {
			return UpdateItem{Kind: "software", Status: "latest", Version: appVersion}
		}
		latest := stable[0]
		for _, release := range stable[1:] {
			if CompareSemver(release.TagName, latest.TagName) > 0 {
				latest = release
			}
		}
		if CompareSemver(latest.TagName, appVersion) <= 0 {
			return UpdateItem{Kind: "software", Status: "latest", Version: appVersion}
		}
		var apks []ReleaseAsset
		for _, asset := range latest.Assets {
			if strings.HasSuffix(asset.Name, ".apk") {
				apks = append(apks, asset)
			}
		}
		if len(apks) != 1 || !sha256DigestRe.MatchString(apks[0].Digest) {
			return fail()
		}
		version := strings.TrimPrefix(latest.TagName, "v")
		asset := apks[0]
		candidates, err := GithubDownloadCandidates(asset.BrowserDownloadURL)
		if err != nil {
			return fail()
		}
		prepared, verified, err := c.ports.Prepare(c.ctx, SoftwareUpdateOptions{
			URL:        asset.BrowserDownloadURL,
			Version:    version,
			Digest:     asset.Digest,
			Candidates: candidates,
		})
		if err != nil || c.assertOpen() != nil {
			return fail()
		}
		if !verified || prepared != version {
			return fail()
		}
		return UpdateItem{Kind: "software", Status: "ready", Version: version, Restart: "software"}
	}

	core := func() UpdateItem {
		fail := func() UpdateItem {
			return UpdateItem{Kind: "core", Status: "error", Error: "内核更新检查失败"}
		}
		releases, err := FetchPublisherReleases(c.ctx, "SagerNet/sing-box", readRelease)
		if err != nil || c.assertOpen() != nil {
			return fail()
		}
		var stable []PublisherRelease
		for _, release := range releases {
			if !release.Draft && !release.Prerelease {
				stable = append(stable, release)
			}
		}
		if len(stable) == 0 {
			return fail()
		}
		latest := stable[0]
		for _, release := range stable[1:] {
			if CompareSemver(release.TagName, latest.TagName) > 0 {
				latest = release
			}
		}
		version := strings.TrimPrefix(latest.TagName, "v")
		status := "latest"
		if CompareSemver(version, singBoxVersion) > 0 {
			status = "incompatible"
		}
		return UpdateItem{Kind: "core", Status: status, Version: version}
	}

	type itemResult struct {
		index int
		item  UpdateItem
	}
	results := make(chan itemResult, 2)
	go func() { results <- itemResult{0, software()} }()
	go func() { results <- itemResult{1, core()} }()
	items := make([]UpdateItem, 2)
	for range 2 {
		r := <-results
		items[r.index] = r.item
	}

	if err := c.assertOpen(); err != nil {
		return UpdateStatusResult{}, err
	}
	next := UpdateSnapshot{Checking: false, LastCheckedAt: nowMillis(), Items: items}
	raw, err := json.Marshal(map[string]any{
		"schema":        1,
		"lastCheckedAt": next.LastCheckedAt,
		"items":         next.Items,
	})
	if err != nil {
		return UpdateStatusResult{}, err
	}
	if err := c.ports.Store.WriteDocument(releaseDocument, string(raw)); err != nil {
		return UpdateStatusResult{}, err
	}
	c.mu.Lock()
	c.snapshot = next
	c.mu.Unlock()
	c.publish()
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.status(), nil
}

// Install：仅「已验证就绪」的软件更新可安装。
func (c *ReleaseChecks) Install(ctx context.Context, kind string) (map[string]any, error) {
	c.mu.Lock()
	if c.closed {
		c.mu.Unlock()
		return nil, errors.New("Release checks are closed")
	}
	ready := false
	for _, item := range c.snapshot.Items {
		if item.Kind == "software" && item.Status == "ready" {
			ready = true
		}
	}
	c.mu.Unlock()
	if kind != "software" || !ready {
		return nil, errors.New("没有已验证的软件更新")
	}
	installationRequested, permissionRequired, err := c.ports.Install(ctx)
	if err != nil {
		return nil, err
	}
	if !installationRequested && !permissionRequired {
		return nil, errors.New("系统安装程序未打开")
	}
	return map[string]any{
		"success":               true,
		"installationRequested": installationRequested,
		"permissionRequired":    permissionRequired,
	}, nil
}

// Close：取消在飞检查。
func (c *ReleaseChecks) Close() {
	c.mu.Lock()
	c.closed = true
	c.mu.Unlock()
	c.cancel()
}
