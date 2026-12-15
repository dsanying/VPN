package business

import (
	"encoding/json"
	"errors"
	"fmt"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"
)

// ---- portable-live-connections.ts + connections-aggregate.ts + portable-live-streams.ts 移植 ----
// 原生订阅引用计数；事件批次触发帧，绝无状态计时器。

// ConnectionEntry：连接明细（types.ts 子集——编排面所需字段）。
type ConnectionEntry struct {
	ID          string         `json:"id"`
	Chains      []string       `json:"chains"`
	Outbound    string         `json:"outbound,omitempty"`
	Rule        string         `json:"rule"`
	RulePayload string         `json:"rulePayload"`
	Upload      *float64       `json:"upload,omitempty"`
	Download    *float64       `json:"download,omitempty"`
	Start       string         `json:"start,omitempty"`
	Metadata    ConnectionMeta `json:"metadata"`
}

type ConnectionMeta struct {
	Host            string `json:"host,omitempty"`
	DestinationIP   string `json:"destinationIP,omitempty"`
	DestinationPort string `json:"destinationPort,omitempty"`
	SourceIP        string `json:"sourceIP,omitempty"`
	SourcePort      string `json:"sourcePort,omitempty"`
	Network         string `json:"network,omitempty"`
	Type            string `json:"type,omitempty"`
	ProcessPath     string `json:"processPath,omitempty"`
	ProcessName     string `json:"processName,omitempty"`
}

// NativeConnectionBatch：原生连接事件批次。
type NativeConnectionBatch struct {
	Reset  bool `json:"reset"`
	Events []struct {
		Type          float64           `json:"type"`
		ID            string            `json:"id"`
		UploadDelta   *float64          `json:"uploadDelta,omitempty"`
		DownloadDelta *float64          `json:"downloadDelta,omitempty"`
		Connection    *NativeConnection `json:"connection,omitempty"`
	} `json:"events"`
}

type NativeConnection struct {
	Source        string   `json:"source"`
	Destination   string   `json:"destination"`
	Domain        string   `json:"domain,omitempty"`
	Network       string   `json:"network,omitempty"`
	Protocol      string   `json:"protocol,omitempty"`
	Outbound      string   `json:"outbound,omitempty"`
	Rule          string   `json:"rule,omitempty"`
	CreatedAt     *float64 `json:"createdAt,omitempty"`
	UploadTotal   *float64 `json:"uploadTotal,omitempty"`
	DownloadTotal *float64 `json:"downloadTotal,omitempty"`
	Packages      []string `json:"packages,omitempty"`
	UID           *float64 `json:"uid,omitempty"`
}

var ipv6SocketRe = regexp.MustCompile(`^\[([^\]]+)\]:(\d+)$`)
var ipv4SocketRe = regexp.MustCompile(`^([^:]+):(\d+)$`)
var packageNameRe = regexp.MustCompile(`^[a-zA-Z0-9_.]+$`)

func parseSocket(value string) (address, port string) {
	if m := ipv6SocketRe.FindStringSubmatch(value); m != nil {
		return m[1], m[2]
	}
	if m := ipv4SocketRe.FindStringSubmatch(value); m != nil {
		return m[1], m[2]
	}
	return value, ""
}

// LiveConnections：只保留活跃连接；缺失归属/出口信息保持未知。
type LiveConnections struct {
	entries map[string]*ConnectionEntry
	limited bool
	maximum int
}

func NewLiveConnections(maximum int) (*LiveConnections, error) {
	if maximum < 1 {
		return nil, errors.New("Invalid connection bound")
	}
	return &LiveConnections{entries: map[string]*ConnectionEntry{}, maximum: maximum}, nil
}

func num(v *float64) (float64, bool) {
	if v == nil {
		return 0, false
	}
	return *v, true
}

// Apply：事件批次应用（0=新增 1=更新 2=关闭）。
func (c *LiveConnections) Apply(batch NativeConnectionBatch) {
	if batch.Reset {
		c.entries = map[string]*ConnectionEntry{}
		c.limited = false
	}
	for _, event := range batch.Events {
		if event.ID == "" {
			continue
		}
		if event.Type == 2 {
			delete(c.entries, event.ID)
			continue
		}
		if event.Type == 1 {
			if previous, ok := c.entries[event.ID]; ok {
				if delta, valid := num(event.UploadDelta); valid && delta >= 0 {
					if previous.Upload == nil {
						zero := float64(0)
						previous.Upload = &zero
					}
					*previous.Upload += delta
				}
				if delta, valid := num(event.DownloadDelta); valid && delta >= 0 {
					if previous.Download == nil {
						zero := float64(0)
						previous.Download = &zero
					}
					*previous.Download += delta
				}
			}
			continue
		}
		value := event.Connection
		if event.Type != 0 || value == nil || value.Source == "" || value.Destination == "" {
			continue
		}
		if _, present := c.entries[event.ID]; !present && len(c.entries) >= c.maximum {
			c.limited = true
			continue
		}
		fromAddress, fromPort := parseSocket(value.Source)
		toAddress, toPort := parseSocket(value.Destination)
		packageName := ""
		for _, name := range value.Packages {
			if packageNameRe.MatchString(name) {
				packageName = name
				break
			}
		}
		entry := &ConnectionEntry{
			ID:          event.ID,
			Rule:        value.Rule,
			RulePayload: "",
			Metadata: ConnectionMeta{
				Host:            value.Domain,
				DestinationIP:   toAddress,
				DestinationPort: toPort,
				SourceIP:        fromAddress,
				SourcePort:      fromPort,
				Network:         value.Network,
				Type:            value.Protocol,
			},
		}
		if value.Outbound != "" {
			entry.Chains = []string{value.Outbound}
			entry.Outbound = value.Outbound
		} else {
			entry.Chains = []string{}
		}
		if v, ok := num(value.UploadTotal); ok {
			entry.Upload = &v
		}
		if v, ok := num(value.DownloadTotal); ok {
			entry.Download = &v
		}
		if v, ok := num(value.CreatedAt); ok && v > 0 && v <= 8.64e15 {
			entry.Start = isoTime(time.UnixMilli(int64(v)))
		}
		if packageName != "" {
			entry.Metadata.ProcessPath = "android-package:" + packageName
			entry.Metadata.ProcessName = packageName
		} else if uid, ok := num(value.UID); ok && uid >= 0 && uid == float64(int64(uid)) {
			entry.Metadata.ProcessName = fmt.Sprintf("UID %d", int64(uid))
		}
		c.entries[event.ID] = entry
	}
}

// ConnectionsSnapshot：连接快照。
type ConnectionsSnapshot struct {
	Source       string                 `json:"source"`
	Connections  []*ConnectionEntry     `json:"connections"`
	At           int64                  `json:"at"`
	Applications []InstalledApplication `json:"applications"`
	Limited      bool                   `json:"limited,omitempty"`
	Unavailable  bool                   `json:"unavailable,omitempty"`
}

func (c *LiveConnections) Snapshot(applications []InstalledApplication, running bool) ConnectionsSnapshot {
	connections := make([]*ConnectionEntry, 0, len(c.entries))
	for _, entry := range c.entries {
		cloned := *entry
		connections = append(connections, &cloned)
	}
	snapshot := ConnectionsSnapshot{
		Source:       "proxy",
		Connections:  connections,
		At:           nowMillis(),
		Applications: applications,
	}
	if c.limited {
		snapshot.Limited = true
	}
	if !running {
		snapshot.Unavailable = true
	}
	return snapshot
}

// ---- 聚合 ----

// TopologyTopN：拓扑 host 节点上限；超出并入 others。
const TopologyTopN = 15
const TopologyOthersKey = "__others__"

type ConnectionAggHost struct {
	Name  string `json:"name"`
	Count int    `json:"count"`
	Flows []struct {
		Outbound string `json:"outbound"`
		Count    int    `json:"count"`
	} `json:"flows"`
}

type ConnectionsAggregate struct {
	Total     int                 `json:"total"`
	Hosts     []ConnectionAggHost `json:"hosts"`
	Outbounds []struct {
		Name  string `json:"name"`
		Count int    `json:"count"`
	} `json:"outbounds"`
	At int64 `json:"at"`
}

func hostNameOf(c *ConnectionEntry) string {
	if c.Metadata.Host != "" {
		return c.Metadata.Host
	}
	if c.Metadata.DestinationIP != "" {
		return c.Metadata.DestinationIP
	}
	if c.RulePayload != "" {
		return c.Rule + ": " + c.RulePayload
	}
	return c.Rule
}

func outboundOf(c *ConnectionEntry) string {
	if len(c.Chains) > 0 && c.Chains[0] != "" {
		return c.Chains[0]
	}
	return "Direct"
}

// AggregateConnections：连接明细 → Top-N host + 出口分布聚合（纯函数）。
// TS 语义：计数降序、等计数保持插入序（JS 稳定排序）；flows/outbounds 同规则。
func AggregateConnections(conns []*ConnectionEntry, at int64, topN int) ConnectionsAggregate {
	if topN <= 0 {
		topN = TopologyTopN
	}
	type hostData struct {
		count     int
		flows     map[string]int
		flowOrder []string
	}
	hostMap := map[string]*hostData{}
	hostOrder := []string{}
	outboundTotals := map[string]int{}
	outboundOrder := []string{}
	addFlow := func(flows map[string]int, order *[]string, key string) {
		if _, present := flows[key]; !present {
			*order = append(*order, key)
		}
		flows[key]++
	}
	for _, c := range conns {
		ob := outboundOf(c)
		if _, present := outboundTotals[ob]; !present {
			outboundOrder = append(outboundOrder, ob)
		}
		outboundTotals[ob]++
		name := hostNameOf(c)
		if strings.TrimSpace(name) == "" {
			continue
		}
		h, present := hostMap[name]
		if !present {
			h = &hostData{flows: map[string]int{}}
			hostMap[name] = h
			hostOrder = append(hostOrder, name)
		}
		h.count++
		addFlow(h.flows, &h.flowOrder, ob)
	}
	names := append([]string{}, hostOrder...)
	sort.SliceStable(names, func(i, j int) bool {
		return hostMap[names[i]].count > hostMap[names[j]].count
	})
	flowsToArr := func(flows map[string]int, order []string) []struct {
		Outbound string `json:"outbound"`
		Count    int    `json:"count"`
	} {
		out := []struct {
			Outbound string `json:"outbound"`
			Count    int    `json:"count"`
		}{}
		for _, outbound := range order {
			out = append(out, struct {
				Outbound string `json:"outbound"`
				Count    int    `json:"count"`
			}{outbound, flows[outbound]})
		}
		return out
	}
	var hosts []ConnectionAggHost
	buildHost := func(name string, d *hostData) ConnectionAggHost {
		return ConnectionAggHost{Name: name, Count: d.count, Flows: flowsToArr(d.flows, d.flowOrder)}
	}
	if len(names) > topN {
		othersFlows := map[string]int{}
		othersOrder := []string{}
		othersCount := 0
		for _, name := range names[topN:] {
			d := hostMap[name]
			othersCount += d.count
			for _, k := range d.flowOrder {
				if _, present := othersFlows[k]; !present {
					othersOrder = append(othersOrder, k)
				}
				othersFlows[k] += d.flows[k]
			}
		}
		for _, name := range names[:topN] {
			hosts = append(hosts, buildHost(name, hostMap[name]))
		}
		hosts = append(hosts, buildHost(TopologyOthersKey, &hostData{count: othersCount, flows: othersFlows, flowOrder: othersOrder}))
	} else {
		for _, name := range names {
			hosts = append(hosts, buildHost(name, hostMap[name]))
		}
	}
	outboundNames := append([]string{}, outboundOrder...)
	sort.SliceStable(outboundNames, func(i, j int) bool {
		return outboundTotals[outboundNames[i]] > outboundTotals[outboundNames[j]]
	})
	outbounds := []struct {
		Name  string `json:"name"`
		Count int    `json:"count"`
	}{}
	for _, name := range outboundNames {
		outbounds = append(outbounds, struct {
			Name  string `json:"name"`
			Count int    `json:"count"`
		}{name, outboundTotals[name]})
	}
	return ConnectionsAggregate{Total: len(conns), Hosts: hosts, Outbounds: outbounds, At: at}
}

func trimSpaceBytes(s string) string {
	start := 0
	for start < len(s) && (s[start] == ' ' || s[start] == '\t' || s[start] == '\n' || s[start] == '\r') {
		start++
	}
	return s[start:]
}

// AggregateSignature：内容规范化签名（兄弟重排不变；计数/成员变则变）。
func AggregateSignature(agg ConnectionsAggregate) string {
	type flow struct {
		Outbound string `json:"outbound"`
		Count    int    `json:"count"`
	}
	type host struct {
		Name  string `json:"name"`
		Count int    `json:"count"`
		Flows []flow `json:"flows"`
	}
	hosts := make([]host, 0, len(agg.Hosts))
	for _, h := range agg.Hosts {
		flows := make([]flow, 0, len(h.Flows))
		for _, f := range h.Flows {
			flows = append(flows, flow{Outbound: f.Outbound, Count: f.Count})
		}
		sort.Slice(flows, func(i, j int) bool { return flows[i].Outbound < flows[j].Outbound })
		hosts = append(hosts, host{Name: h.Name, Count: h.Count, Flows: flows})
	}
	sort.Slice(hosts, func(i, j int) bool { return hosts[i].Name < hosts[j].Name })
	outbounds := append([]struct {
		Name  string `json:"name"`
		Count int    `json:"count"`
	}{}, agg.Outbounds...)
	sort.Slice(outbounds, func(i, j int) bool { return outbounds[i].Name < outbounds[j].Name })
	// TS JSON.stringify({total, hosts, outbounds})：键序固定为声明序（非字典序），签名参与相等判定。
	hostsRaw, _ := json.Marshal(hosts)
	outboundsRaw, _ := json.Marshal(outbounds)
	var b strings.Builder
	b.WriteString(`{"total":`)
	b.WriteString(strconv.Itoa(agg.Total))
	b.WriteString(`,"hosts":`)
	b.Write(hostsRaw)
	b.WriteString(`,"outbounds":`)
	b.Write(outboundsRaw)
	b.WriteByte('}')
	return b.String()
}

// ---- 实时流编排 ----

// TrafficStats：流量统计快照。
type TrafficStats struct {
	Source            string  `json:"source"`
	SampledAt         int64   `json:"sampledAt"`
	UploadSpeed       float64 `json:"uploadSpeed"`
	DownloadSpeed     float64 `json:"downloadSpeed"`
	TotalUpload       float64 `json:"totalUpload"`
	TotalDownload     float64 `json:"totalDownload"`
	ActiveConnections float64 `json:"activeConnections"`
}

// LivePorts：宿主端口（订阅/发射/运行态/应用清单）。
type LivePorts struct {
	Subscribe    func(topics []string) error
	Emit         func(channel string, value any)
	Running      func() bool
	Applications func() ([]InstalledApplication, error)
}

// LiveStreams：原生订阅引用计数；事件批次触发帧。
type LiveStreams struct {
	ports LivePorts

	mu           sync.Mutex
	counts       map[string]int
	owners       map[string]map[string]int
	connections  *LiveConnections
	applications []InstalledApplication
	aggregateKey string
	stats        *TrafficStats
	closed       bool
	subscribing  sync.Mutex
}

func NewLiveStreams(ports LivePorts) *LiveStreams {
	connections, _ := NewLiveConnections(20000)
	return &LiveStreams{
		ports:       ports,
		counts:      map[string]int{},
		owners:      map[string]map[string]int{},
		connections: connections,
	}
}

// Subscription：主题订阅计数（topic ∈ stats/aggregate/detail）。
func (s *LiveStreams) Subscription(topic string, enabled bool, owner string) error {
	s.mu.Lock()
	if s.closed {
		s.mu.Unlock()
		return errors.New("Streams are closed")
	}
	if topic != "stats" && topic != "aggregate" && topic != "detail" {
		s.mu.Unlock()
		return errors.New("Invalid stream topic")
	}
	if owner == "" {
		owner = "default"
	}
	owned := s.owners[owner]
	if owned == nil {
		owned = map[string]int{}
	}
	previous := owned[topic]
	next := previous
	if enabled {
		next++
	} else {
		next--
	}
	if next < 0 {
		next = 0
	}
	owned[topic] = next
	s.owners[owner] = owned
	s.counts[topic] += next - previous
	stats := s.stats
	counts := copyCounts(s.counts)
	s.mu.Unlock()

	if err := s.updateSubscriptions(counts); err != nil {
		return err
	}
	if enabled {
		s.mu.Lock()
		closed := s.closed
		s.mu.Unlock()
		if !closed {
			if topic == "stats" {
				if stats != nil && s.ports.Emit != nil {
					s.ports.Emit(EventStatsUpdated, stats)
				}
			} else {
				s.frame(true)
				go func() {
					if apps, err := s.ports.Applications(); err == nil {
						s.mu.Lock()
						s.applications = apps
						closed := s.closed
						s.mu.Unlock()
						if !closed {
							s.frame(true)
						}
					}
				}()
			}
		}
	}
	return nil
}

func copyCounts(in map[string]int) map[string]int {
	out := make(map[string]int, len(in))
	for k, v := range in {
		out[k] = v
	}
	return out
}

// ReleaseOwner：视图销毁释放其全部订阅。
func (s *LiveStreams) ReleaseOwner(owner string) error {
	s.mu.Lock()
	owned := s.owners[owner]
	if owned == nil || s.closed {
		s.mu.Unlock()
		return nil
	}
	delete(s.owners, owner)
	for topic, count := range owned {
		s.counts[topic] -= count
	}
	counts := copyCounts(s.counts)
	s.mu.Unlock()
	return s.updateSubscriptions(counts)
}

func (s *LiveStreams) updateSubscriptions(counts map[string]int) error {
	topics := []string{"logs"}
	if counts["stats"] > 0 {
		topics = append(topics, "stats")
	}
	if counts["aggregate"] > 0 || counts["detail"] > 0 {
		topics = append(topics, "connections")
	}
	s.subscribing.Lock()
	defer s.subscribing.Unlock()
	return s.ports.Subscribe(topics)
}

// Event：原生事件批次（connections/stats）。
func (s *LiveStreams) Event(topic string, data any) {
	s.mu.Lock()
	if s.closed {
		s.mu.Unlock()
		return
	}
	if topic == "connections" {
		raw, err := json.Marshal(data)
		if err == nil {
			var batch NativeConnectionBatch
			if json.Unmarshal(raw, &batch) == nil && batch.Events != nil {
				s.connections.Apply(batch)
				s.mu.Unlock()
				s.frame(false)
				return
			}
		}
		s.mu.Unlock()
		return
	}
	if topic == "stats" {
		m, ok := data.(map[string]any)
		if !ok {
			s.mu.Unlock()
			return
		}
		available, _ := m["trafficAvailable"].(bool)
		nums := []float64{}
		valid := available
		for _, key := range []string{"uploadSpeed", "downloadSpeed", "uploadTotal", "downloadTotal", "connectionCount"} {
			n, isNum := m[key].(float64)
			if !isNum || n < 0 {
				valid = false
				break
			}
			nums = append(nums, n)
		}
		if !valid {
			s.mu.Unlock()
			return
		}
		stats := &TrafficStats{
			Source:            "proxy",
			SampledAt:         nowMillis(),
			UploadSpeed:       nums[0],
			DownloadSpeed:     nums[1],
			TotalUpload:       nums[2],
			TotalDownload:     nums[3],
			ActiveConnections: nums[4],
		}
		s.stats = stats
		emit := s.counts["stats"] > 0
		s.mu.Unlock()
		if emit && s.ports.Emit != nil {
			s.ports.Emit(EventStatsUpdated, stats)
		}
		return
	}
	s.mu.Unlock()
}

// StateChanged：核心状态变化（停止即清空连接与统计）。
func (s *LiveStreams) StateChanged() {
	if !s.ports.Running() {
		s.connections.Apply(NativeConnectionBatch{Reset: true, Events: []struct {
			Type          float64           `json:"type"`
			ID            string            `json:"id"`
			UploadDelta   *float64          `json:"uploadDelta,omitempty"`
			DownloadDelta *float64          `json:"downloadDelta,omitempty"`
			Connection    *NativeConnection `json:"connection,omitempty"`
		}{}})
		s.mu.Lock()
		s.stats = nil
		s.mu.Unlock()
	}
	s.frame(true)
}

func (s *LiveStreams) frame(force bool) {
	s.mu.Lock()
	if s.closed || (s.counts["detail"] == 0 && s.counts["aggregate"] == 0) {
		s.mu.Unlock()
		return
	}
	snapshot := s.connections.Snapshot(s.applications, s.ports.Running())
	emitDetail := s.counts["detail"] > 0
	emitAggregate := s.counts["aggregate"] > 0
	var aggregate map[string]any
	var key string
	if emitAggregate {
		agg := AggregateConnections(snapshot.Connections, snapshot.At, TopologyTopN)
		key = AggregateSignature(agg)
		if force || key != s.aggregateKey {
			s.aggregateKey = key
			raw, _ := json.Marshal(agg)
			aggregate = map[string]any{}
			_ = json.Unmarshal(raw, &aggregate)
			aggregate["source"] = "proxy"
			aggregate["applications"] = s.applications
		} else {
			emitAggregate = false
		}
	}
	s.mu.Unlock()
	if s.ports.Emit == nil {
		return
	}
	if emitDetail {
		s.ports.Emit(EventConnectionsDetail, snapshot)
	}
	if emitAggregate {
		s.ports.Emit(EventConnectionsAggregate, aggregate)
	}
}

// Close：退订全部主题。
func (s *LiveStreams) Close() error {
	s.mu.Lock()
	s.closed = true
	s.counts = map[string]int{}
	s.owners = map[string]map[string]int{}
	s.mu.Unlock()
	return s.ports.Subscribe([]string{})
}
