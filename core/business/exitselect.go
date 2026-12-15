package business

import (
	"math"
	"sort"
	"strings"
)

// ---- exit-selection.ts + fallback-exit.ts + node-identity.ts 地区证据 + country.ts 归一化 ----

// ISO alpha-2 现行代码集（country.ts COUNTRIES；ICU 显示名存在性在 Go 侧以集合成员为准——
// fallback:'none' 下全部现行码均有显示名，语义等价）。
const isoCountries = "AD AE AF AG AI AL AM AO AQ AR AS AT AU AW AX AZ BA BB BD BE BF BG BH BI BJ BL BM BN BO BQ BR BS BT BV BW BY BZ CA CC CD CF CG CH CI CK CL CM CN CO CR CU CV CW CX CY CZ DE DJ DK DM DO DZ EC EE EG EH ER ES ET FI FJ FK FM FO FR GA GB GD GE GF GG GH GI GL GM GN GP GQ GR GS GT GU GW GY HK HM HN HR HT HU ID IE IL IM IN IO IQ IR IS IT JE JM JO JP KE KG KH KI KM KN KP KR KW KY KZ LA LB LC LI LK LR LS LT LU LV LY MA MC MD ME MF MG MH MK ML MM MN MO MP MQ MR MS MT MU MV MW MX MY MZ NA NC NE NF NG NI NL NO NP NR NU NZ OM PA PE PF PG PH PK PL PM PN PR PS PT PW PY QA RE RO RS RU RW SA SB SC SD SE SG SH SI SJ SK SL SM SN SO SR SS ST SV SX SY SZ TC TD TF TG TH TJ TK TL TM TN TO TR TT TV TW TZ UA UG UM US UY UZ VA VC VE VG VI VN VU WF WS YE YT ZA ZM ZW"

var countrySet = func() map[string]bool {
	out := map[string]bool{}
	for _, code := range strings.Fields(isoCountries) {
		out[code] = true
	}
	return out
}()

// NormalizeCountryCode：trim + uppercase + 现行 ISO 码 → lowercase；否则空。
func NormalizeCountryCode(value any) string {
	s, ok := value.(string)
	if !ok {
		return ""
	}
	code := strings.ToUpper(strings.TrimSpace(s))
	if !countrySet[code] {
		return ""
	}
	return strings.ToLower(code)
}

// RegionDetail：探测记录（exit 优先，gateway 次之，绝不混充）。
type RegionDetail struct {
	Exit    *ProbeFact
	Gateway *ProbeFact
}

// NodeRegionCode：exit 证据优先；gateway 单独标注。
func NodeRegionCode(detail *RegionDetail) string {
	if detail == nil {
		return ""
	}
	if detail.Exit != nil {
		if code := NormalizeCountryCode(detail.Exit.CountryCode); code != "" {
			return code
		}
	}
	if detail.Gateway != nil {
		if code := NormalizeCountryCode(detail.Gateway.CountryCode); code != "" {
			return code
		}
	}
	return ""
}

// ExitRankingContext：排名上下文，字段全可选。
type ExitRankingContext struct {
	PreviousSubscriptionID  string
	HasPreviousSubscription bool
	PreviousRegionCode      string
	LatencyMap              map[string]float64
	RegionMap               map[string]*RegionDetail
}

// RankExitCandidates：排名键（越小越优）：同订阅 > 同地区 > 正延迟 > 延迟值 > 列表序。
func RankExitCandidates(candidates []map[string]any, context ExitRankingContext) []map[string]any {
	prevRegion := strings.ToLower(context.PreviousRegionCode)
	type scored struct {
		server                                        map[string]any
		index                                         int
		sameSubscription, sameRegion, positiveLatency int
		latency                                       float64
	}
	entries := make([]scored, 0, len(candidates))
	for index, server := range candidates {
		id := asStr(server["id"])
		sameSub := 1
		if context.HasPreviousSubscription && asStr(server["subscriptionId"]) == context.PreviousSubscriptionID {
			sameSub = 0
		}
		region := ""
		if context.RegionMap != nil {
			region = NodeRegionCode(context.RegionMap[id])
		}
		sameReg := 1
		if prevRegion != "" && region == prevRegion {
			sameReg = 0
		}
		latency, has := context.LatencyMap[id]
		positive := 1
		if has && latency > 0 {
			positive = 0
		} else {
			latency = math.Inf(1)
		}
		entries = append(entries, scored{server, index, sameSub, sameReg, positive, latency})
	}
	sort.SliceStable(entries, func(i, j int) bool {
		a, b := entries[i], entries[j]
		if a.sameSubscription != b.sameSubscription {
			return a.sameSubscription < b.sameSubscription
		}
		if a.sameRegion != b.sameRegion {
			return a.sameRegion < b.sameRegion
		}
		if a.positiveLatency != b.positiveLatency {
			return a.positiveLatency < b.positiveLatency
		}
		if a.latency != b.latency {
			return a.latency < b.latency
		}
		return a.index < b.index
	})
	out := make([]map[string]any, 0, len(entries))
	for _, entry := range entries {
		out = append(out, entry.server)
	}
	return out
}

// isViableFallbackExit：配置齐备 + 承载全出网流量。
func isViableFallbackExit(server map[string]any) bool {
	return isServerComplete(server) && meshNodeCarriesFullTunnel(server)
}

// PickViableFallbackExit：可用兜底出口 id；空候选 → 空串（调用方置 DIRECT 哨兵）。
func PickViableFallbackExit(servers []map[string]any, context ExitRankingContext) string {
	viable := make([]map[string]any, 0, len(servers))
	for _, s := range servers {
		if isViableFallbackExit(s) {
			viable = append(viable, s)
		}
	}
	ranked := RankExitCandidates(viable, context)
	if len(ranked) == 0 {
		return ""
	}
	return asStr(ranked[0]["id"])
}
