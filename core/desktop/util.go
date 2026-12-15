package desktop

// shared/ 侧纯函数依赖的直译（桌面链消费子集）：
// fakeip-filter / browser-doh / system-proxy-bypass / region-routing / neighbor /
// ip(CIDR 算术) / tun-defaults / tun-interface / tun-route-exclude / rules /
// endpoint-routes / direct-selection / runtime-policy / routing-data-needs / country。

import (
	"math/big"
	"regexp"
	"strconv"
	"strings"

	core "github.com/dsanying/shadowvpn-core"
)

// ---- collections ----

func dedupe(items []string) []string     { return core.Dedupe(items) }
func dedupeTrim(items []string) []string { return core.DedupeTrim(items) }

// ---- fakeip-filter.ts ----

var fakeipFilterCaptiveDomains = []string{
	"captive.apple.com",
	"connectivitycheck.gstatic.com",
	"connectivitycheck.android.com",
	"msftconnecttest.com",
	"www.msftconnecttest.com",
	"msftncsi.com",
	"www.msftncsi.com",
	"dns.msftncsi.com",
	"detectportal.firefox.com",
	"network-test.debian.org",
	"connect.rom.miui.com",
}

var fakeipFilterNtpSuffixes = []string{
	"ntp.org",
	"time.windows.com",
	"time.apple.com",
	"time.cloudflare.com",
	"time.nist.gov",
	"time.android.com",
}

var fakeipFilterNtpStunKeywords = []string{"ntp", "stun"}

const fakeipInet4Range = "198.18.0.0/15"
const fakeipInet6Range = "2001:2::/48"

// ---- browser-doh.ts ----

var defaultBrowserDohKeywords = []string{
	"dns.google",
	"cloudflare-dns.com",
	"doh.opendns.com",
	"dns.quad9.net",
	"one.one.one.one",
}

// effectiveBrowserDohKeywords：blockBrowserDoh===false → 空；清单未设置 → 默认；否则用户清单 trim 去空。
func effectiveBrowserDohKeywords(config *UserConfig) []string {
	if config.BlockBrowserDoh != nil && *config.BlockBrowserDoh == false {
		return []string{}
	}
	list := config.BrowserDohList
	if list == nil {
		list = append([]string{}, defaultBrowserDohKeywords...)
	}
	out := []string{}
	for _, s := range list {
		if t := strings.TrimSpace(s); t != "" {
			out = append(out, t)
		}
	}
	return out
}

// ---- system-proxy-bypass.ts ----

var defaultBypassLan = []string{
	"10.0.0.0/8",
	"100.64.0.0/10",
	"127.0.0.0/8",
	"169.254.0.0/16",
	"172.16.0.0/12",
	"192.0.0.0/24",
	"192.88.99.0/24",
	"192.168.0.0/16",
	"224.0.0.0/4",
	"233.252.0.0/24",
	"240.0.0.0/4",
	"fc00::/7",
	"fe80::/10",
	"localhost",
	"*.local",
}

// effectiveBypassLan：开关关（=== false）→ []；开 → 用户清单，缺省取默认。
func effectiveBypassLan(config *UserConfig) []string {
	if config.BypassLAN != nil && *config.BypassLAN == false {
		return []string{}
	}
	if config.BypassLANList != nil {
		return config.BypassLANList
	}
	return append([]string{}, defaultBypassLan...)
}

var ipv4CidrRe = regexp.MustCompile(`^(?:\d{1,3}\.){3}\d{1,3}/\d{1,2}$`)

func isIpv4Cidr(s string) bool { return ipv4CidrRe.MatchString(strings.TrimSpace(s)) }

var ipv6CidrPrefixRe = regexp.MustCompile(`^\d{1,3}$`)
var ipv6AddrRe = regexp.MustCompile(`^[0-9a-fA-F:]+$`)

func isIpv6Cidr(s string) bool {
	t := strings.TrimSpace(s)
	slash := strings.Index(t, "/")
	if slash < 0 {
		return false
	}
	addr, prefix := t[:slash], t[slash+1:]
	if !ipv6CidrPrefixRe.MatchString(prefix) || atoiStrict(prefix) > 128 {
		return false
	}
	return strings.Contains(addr, ":") && ipv6AddrRe.MatchString(addr)
}

func atoiStrict(s string) int {
	n := 0
	for i := range len(s) {
		if s[i] < '0' || s[i] > '9' {
			return -1
		}
		n = n*10 + int(s[i]-'0')
	}
	return n
}

func isIpCidrShape(s string) bool { return isIpv4Cidr(s) || isIpv6Cidr(s) }

// bypassLanCidrs：清单中的 IP CIDR 条目（滤掉域名/通配/localhost）。
func bypassLanCidrs(list []string) []string {
	out := []string{}
	for _, s := range list {
		if t := strings.TrimSpace(s); isIpCidrShape(t) {
			out = append(out, t)
		}
	}
	return out
}

// ---- country.ts（子集）----

var isoCountries = func() map[string]bool {
	m := map[string]bool{}
	for _, c := range strings.Fields("AD AE AF AG AI AL AM AO AQ AR AS AT AU AW AX AZ BA BB BD BE BF BG BH BI BJ BL BM BN BO BQ BR BS BT BV BW BY BZ CA CC CD CF CG CH CI CK CL CM CN CO CR CU CV CW CX CY CZ DE DJ DK DM DO DZ EC EE EG EH ER ES ET FI FJ FK FM FO FR GA GB GD GE GF GG GH GI GL GM GN GP GQ GR GS GT GU GW GY HK HM HN HR HT HU ID IE IL IM IN IO IQ IR IS IT JE JM JO JP KE KG KH KI KM KN KP KR KW KY KZ LA LB LC LI LK LR LS LT LU LV LY MA MC MD ME MF MG MH MK ML MM MN MO MP MQ MR MS MT MU MV MW MX MY MZ NA NC NE NF NG NI NL NO NP NR NU NZ OM PA PE PF PG PH PK PL PM PN PR PS PT PW PY QA RE RO RS RU RW SA SB SC SD SE SG SH SI SJ SK SL SM SN SO SR SS ST SV SX SY SZ TC TD TF TG TH TJ TK TL TM TN TO TR TT TV TW TZ UA UG UM US UY UZ VA VC VE VG VI VN VU WF WS YE YT ZA ZM ZW") {
		m[c] = true
	}
	return m
}()

// normalizeCountryCode：COUNTRIES 成员（大写）→ 小写码；否则空。
func normalizeCountryCode(value string) string {
	code := strings.ToUpper(strings.TrimSpace(value))
	if !isoCountries[code] {
		return ""
	}
	return strings.ToLower(code)
}

// ---- region-routing.ts ----

func defaultRegionRouting() RegionRouting {
	return RegionRouting{Enabled: true, Region: "cn", Reverse: false}
}

// effectiveRegionRouting：缺省=默认中国大陆正向。
func effectiveRegionRouting(config *UserConfig) RegionRouting {
	if config.RegionRouting != nil {
		return *config.RegionRouting
	}
	return defaultRegionRouting()
}

type geoPair struct {
	geosite []string
	geoip   []string
}

var regionLocalGeo = map[string]geoPair{
	"cn": {geosite: []string{"geosite-cn"}, geoip: []string{"geoip-cn"}},
	"ir": {geosite: []string{"geosite-category-ir"}, geoip: []string{"geoip-ir"}},
	"ru": {geosite: []string{"geosite-category-ru"}, geoip: []string{"geoip-ru"}},
}

var regionForeignGeo = map[string][]string{
	"cn": {"geosite-geolocation-!cn"},
	"ir": {},
	"ru": {},
}

func localRegionGeo(region RegionRouting) geoPair {
	if !region.Automatic {
		if g, ok := regionLocalGeo[region.Region]; ok {
			return g
		}
		return geoPair{geosite: []string{}, geoip: []string{}}
	}
	country := normalizeCountryCode(region.Region)
	if country == "" {
		return geoPair{geosite: []string{}, geoip: []string{}}
	}
	return geoPair{geosite: []string{}, geoip: []string{"geoip-" + country}}
}

func foreignRegionGeo(region RegionRouting) []string {
	if region.Automatic {
		return []string{}
	}
	if g, ok := regionForeignGeo[region.Region]; ok {
		return g
	}
	return []string{}
}

// smartBaselineGeoTags：仅 smart + enabled 非空；越界 region → 空集（fail-safe）。
func smartBaselineGeoTags(config *UserConfig) map[string]bool {
	if proxyModeLower(config) != "smart" {
		return map[string]bool{}
	}
	rr := effectiveRegionRouting(config)
	if !rr.Enabled {
		return map[string]bool{}
	}
	local := localRegionGeo(rr)
	foreign := foreignRegionGeo(rr)
	tags := map[string]bool{}
	for _, t := range local.geosite {
		tags[t] = true
	}
	for _, t := range local.geoip {
		tags[t] = true
	}
	for _, t := range foreign {
		tags[t] = true
	}
	return tags
}

// routingDataNeeds：smartBaselineGeoTags + geosite-private（非 direct 且 bypassLAN 未关）。
func routingDataNeeds(config *UserConfig) map[string]bool {
	tags := smartBaselineGeoTags(config)
	if proxyModeLower(config) != "direct" && !(config.BypassLAN != nil && *config.BypassLAN == false) {
		tags["geosite-private"] = true
	}
	return tags
}

func proxyModeLower(config *UserConfig) string {
	m := config.ProxyMode
	if m == "" {
		m = "smart"
	}
	return strings.ToLower(m)
}

// ---- neighbor.ts ----

var (
	macColonRe = regexp.MustCompile(`^[0-9a-fA-F]{2}(:[0-9a-fA-F]{2}){5}$`)
	macDashRe  = regexp.MustCompile(`^[0-9a-fA-F]{2}(-[0-9a-fA-F]{2}){5}$`)
	macCiscoRe = regexp.MustCompile(`^[0-9a-fA-F]{4}\.[0-9a-fA-F]{4}\.[0-9a-fA-F]{4}$`)
)

func isValidMacAddress(value string) bool {
	v := strings.TrimSpace(value)
	if v == "" {
		return false
	}
	return macColonRe.MatchString(v) || macDashRe.MatchString(v) || macCiscoRe.MatchString(v)
}

var hostnameRe = regexp.MustCompile(`^[a-zA-Z0-9](?:[a-zA-Z0-9-]{0,61}[a-zA-Z0-9])?(?:\.[a-zA-Z0-9](?:[a-zA-Z0-9-]{0,61}[a-zA-Z0-9])?)*$`)

func isValidSourceHostname(value string) bool {
	v := strings.TrimSpace(value)
	if v == "" || len(v) > 253 {
		return false
	}
	return hostnameRe.MatchString(v)
}

// normalizeNeighborDomain：去全部前导点后加一个；纯点 → "."；空 → ""（null 语义）。
func normalizeNeighborDomain(value string) string {
	v := strings.TrimSpace(value)
	if v == "" {
		return ""
	}
	v = strings.TrimLeft(v, ".")
	if v == "" {
		return "."
	}
	return "." + v
}

func isSourceDeviceMatchSupported(platform string) bool {
	p := strings.ToLower(platform)
	return p == "linux" || p == "darwin"
}

func isTunMacFilterSupported(platform string) bool {
	return strings.ToLower(platform) == "linux"
}

// ---- ip.ts：CIDR 算术（v4 uint32 / v6 big.Int）----

func parseIpv4Cidr(cidr string) (uint32, int, bool) {
	parts := strings.Split(strings.TrimSpace(cidr), "/")
	prefix := 32
	if len(parts) == 2 {
		p := atoiStrict(parts[1])
		if p < 0 {
			return 0, 0, false
		}
		prefix = p
	} else if len(parts) > 2 {
		return 0, 0, false
	}
	if !core.IsIpv4(parts[0]) || prefix < 0 || prefix > 32 {
		return 0, 0, false
	}
	o := strings.Split(parts[0], ".")
	var ipInt uint32
	for _, seg := range o {
		ipInt = ipInt<<8 | uint32(atoiStrict(seg))
	}
	var mask uint32
	if prefix == 0 {
		mask = 0
	} else {
		mask = 0xffffffff << (32 - prefix)
	}
	return ipInt & mask, prefix, true
}

func ipv4CidrsOverlap(a, b string) bool {
	na, pa, okA := parseIpv4Cidr(a)
	nb, pb, okB := parseIpv4Cidr(b)
	if !okA || !okB {
		return false
	}
	minPrefix := min(pa, pb)
	if minPrefix == 0 {
		return true
	}
	mask := uint32(0xffffffff) << (32 - minPrefix)
	return na&mask == nb&mask
}

func ipv6ToBigInt(addr string) (*big.Int, bool) {
	a := strings.TrimSpace(addr)
	if !strings.Contains(a, ":") || !ipv6AddrRe.MatchString(a) {
		return nil, false
	}
	halves := strings.Split(a, "::")
	if len(halves) > 2 {
		return nil, false
	}
	head := []string{}
	if halves[0] != "" {
		head = strings.Split(halves[0], ":")
	}
	tail := []string{}
	if len(halves) == 2 && halves[1] != "" {
		tail = strings.Split(halves[1], ":")
	}
	if len(halves) == 1 && len(head) != 8 {
		return nil, false
	}
	fill := 8 - len(head) - len(tail)
	minFill := 0
	if len(halves) == 2 {
		minFill = 1
	}
	if fill < minFill {
		return nil, false
	}
	groups := append([]string{}, head...)
	if len(halves) == 2 {
		for range fill {
			groups = append(groups, "0")
		}
	}
	groups = append(groups, tail...)
	if len(groups) != 8 {
		return nil, false
	}
	v := big.NewInt(0)
	for _, g := range groups {
		if len(g) == 0 || len(g) > 4 {
			return nil, false
		}
		n, err := strconv.ParseInt(g, 16, 64)
		if err != nil {
			return nil, false
		}
		v = new(big.Int).Lsh(v, 16)
		v = new(big.Int).Or(v, big.NewInt(n))
	}
	return v, true
}

var v6Full = new(big.Int).Sub(new(big.Int).Lsh(big.NewInt(1), 128), big.NewInt(1))

func v6Mask(prefix int) *big.Int {
	if prefix == 0 {
		return big.NewInt(0)
	}
	low := new(big.Int).Sub(new(big.Int).Lsh(big.NewInt(1), uint(128-prefix)), big.NewInt(1))
	return new(big.Int).Xor(v6Full, low)
}

func parseIpv6Cidr(cidr string) (*big.Int, int, bool) {
	parts := strings.Split(strings.TrimSpace(cidr), "/")
	prefix := 128
	if len(parts) == 2 {
		p := atoiStrict(parts[1])
		if p < 0 {
			return nil, 0, false
		}
		prefix = p
	} else if len(parts) > 2 {
		return nil, 0, false
	}
	if prefix < 0 || prefix > 128 {
		return nil, 0, false
	}
	v, ok := ipv6ToBigInt(parts[0])
	if !ok {
		return nil, 0, false
	}
	return new(big.Int).And(v, v6Mask(prefix)), prefix, true
}

func ipv6CidrsOverlap(a, b string) bool {
	na, pa, okA := parseIpv6Cidr(a)
	nb, pb, okB := parseIpv6Cidr(b)
	if !okA || !okB {
		return false
	}
	minPrefix := min(pa, pb)
	if minPrefix == 0 {
		return true
	}
	mask := v6Mask(minPrefix)
	return new(big.Int).And(na, mask).Cmp(new(big.Int).And(nb, mask)) == 0
}

func cidrsOverlap(a, b string) bool {
	return ipv4CidrsOverlap(a, b) || ipv6CidrsOverlap(a, b)
}

func cidrOverlapsAny(target string, candidates []string) bool {
	for _, c := range candidates {
		if cidrsOverlap(target, c) {
			return true
		}
	}
	return false
}

func v4Contains(outerNet uint32, outerPfx int, innerNet uint32, innerPfx int) bool {
	if outerPfx > innerPfx {
		return false
	}
	var mask uint32
	if outerPfx == 0 {
		mask = 0
	} else {
		mask = 0xffffffff << (32 - outerPfx)
	}
	return innerNet&mask == outerNet
}

func v6Contains(outerNet *big.Int, outerPfx int, innerNet *big.Int, innerPfx int) bool {
	if outerPfx > innerPfx {
		return false
	}
	mask := v6Mask(outerPfx)
	return new(big.Int).And(innerNet, mask).Cmp(outerNet) == 0
}

// cidrContains：outer ⊇ inner（家族感知；跨族/非法恒 false）。
func cidrContains(outer, inner string) bool {
	o4, op4, okO4 := parseIpv4Cidr(outer)
	i4, ip4, okI4 := parseIpv4Cidr(inner)
	if okO4 && okI4 {
		return v4Contains(o4, op4, i4, ip4)
	}
	o6, op6, okO6 := parseIpv6Cidr(outer)
	i6, ip6, okI6 := parseIpv6Cidr(inner)
	if okO6 && okI6 {
		return v6Contains(o6, op6, i6, ip6)
	}
	return false
}

func partitionCidrsByOverlap(cidrs []string, ranges []string) (overlapping []string, disjoint []string) {
	overlapping = []string{}
	disjoint = []string{}
	for _, c := range cidrs {
		if len(ranges) > 0 && cidrOverlapsAny(c, ranges) {
			overlapping = append(overlapping, c)
		} else {
			disjoint = append(disjoint, c)
		}
	}
	return overlapping, disjoint
}

type v4net struct {
	net uint32
	pfx int
}

func excludeV4(base, carve v4net) []v4net {
	if !v4Contains(base.net, base.pfx, carve.net, carve.pfx) {
		if v4Contains(carve.net, carve.pfx, base.net, base.pfx) {
			return nil
		}
		return []v4net{base}
	}
	if base.pfx == carve.pfx {
		return nil
	}
	childPfx := base.pfx + 1
	blockSize := uint32(1) << (32 - childPfx)
	left := v4net{base.net, childPfx}
	right := v4net{base.net + blockSize, childPfx}
	return append(excludeV4(left, carve), excludeV4(right, carve)...)
}

func fmtV4(net uint32, prefix int) string {
	return itoa(int(net>>24&255)) + "." + itoa(int(net>>16&255)) + "." + itoa(int(net>>8&255)) + "." + itoa(int(net&255)) + "/" + itoa(prefix)
}

func itoa(n int) string {
	return strconv.Itoa(n)
}

type v6net struct {
	net *big.Int
	pfx int
}

func excludeV6(base, carve v6net) []v6net {
	if !v6Contains(base.net, base.pfx, carve.net, carve.pfx) {
		if v6Contains(carve.net, carve.pfx, base.net, base.pfx) {
			return nil
		}
		return []v6net{base}
	}
	if base.pfx == carve.pfx {
		return nil
	}
	childPfx := base.pfx + 1
	blockSize := new(big.Int).Lsh(big.NewInt(1), uint(128-childPfx))
	left := v6net{base.net, childPfx}
	right := v6net{new(big.Int).Add(base.net, blockSize), childPfx}
	return append(excludeV6(left, carve), excludeV6(right, carve)...)
}

func fmtV6(net *big.Int, prefix int) string {
	groups := make([]string, 8)
	for i := 7; i >= 0; i-- {
		g := new(big.Int).And(new(big.Int).Rsh(net, uint(i*16)), big.NewInt(0xffff))
		groups[7-i] = g.Text(16)
	}
	// 压缩最长连续 0 段为 ::（至少 2 组）。
	bestStart, bestLen := -1, 0
	curStart, curLen := -1, 0
	for i := range 8 {
		if groups[i] == "0" {
			if curStart < 0 {
				curStart = i
			}
			curLen++
			if curLen > bestLen {
				bestLen = curLen
				bestStart = curStart
			}
		} else {
			curStart = -1
			curLen = 0
		}
	}
	var addr string
	if bestLen < 2 {
		addr = strings.Join(groups, ":")
	} else {
		addr = strings.Join(groups[:bestStart], ":") + "::" + strings.Join(groups[bestStart+bestLen:], ":")
	}
	return addr + "/" + itoa(prefix)
}

// subtractCidrs：(∪base) ∖ (∪carve) 的 CIDR 列表（家族感知；不可解析 base 原样保留、carve 忽略）。
func subtractCidrs(base []string, carve []string) []string {
	carveV4 := []v4net{}
	carveV6 := []v6net{}
	for _, c := range carve {
		if n, p, ok := parseIpv4Cidr(c); ok {
			carveV4 = append(carveV4, v4net{n, p})
			continue
		}
		if n, p, ok := parseIpv6Cidr(c); ok {
			carveV6 = append(carveV6, v6net{n, p})
		}
	}
	out := []string{}
	for _, b := range base {
		if n, p, ok := parseIpv4Cidr(b); ok {
			pieces := []v4net{{n, p}}
			for _, cv := range carveV4 {
				next := []v4net{}
				for _, piece := range pieces {
					next = append(next, excludeV4(piece, cv)...)
				}
				pieces = next
				if len(pieces) == 0 {
					break
				}
			}
			for _, piece := range pieces {
				out = append(out, fmtV4(piece.net, piece.pfx))
			}
			continue
		}
		if n, p, ok := parseIpv6Cidr(b); ok {
			pieces := []v6net{{n, p}}
			for _, cv := range carveV6 {
				next := []v6net{}
				for _, piece := range pieces {
					next = append(next, excludeV6(piece, cv)...)
				}
				pieces = next
				if len(pieces) == 0 {
					break
				}
			}
			for _, piece := range pieces {
				out = append(out, fmtV6(piece.net, piece.pfx))
			}
			continue
		}
		out = append(out, b)
	}
	return out
}

// ---- rules.ts（子集）----

func isStrictIpv4(addr string) bool {
	octets := strings.Split(addr, ".")
	if len(octets) != 4 {
		return false
	}
	for _, o := range octets {
		if len(o) == 0 || len(o) > 3 {
			return false
		}
		if len(o) > 1 && o[0] == '0' {
			return false
		}
		n := atoiStrict(o)
		if n < 0 || n > 255 {
			return false
		}
	}
	return true
}

func isStrictIpv6(addr string) bool {
	parts := strings.Split(addr, "::")
	if len(parts) > 2 {
		return false
	}
	hasCompression := len(parts) == 2
	left := []string{}
	if parts[0] != "" {
		left = strings.Split(parts[0], ":")
	}
	right := []string{}
	if hasCompression && parts[1] != "" {
		right = strings.Split(parts[1], ":")
	}
	groups := append(append([]string{}, left...), right...)
	ipv4Suffix := false
	for i, g := range groups {
		if i == len(groups)-1 && strings.Contains(g, ".") {
			if !isStrictIpv4(g) {
				return false
			}
			ipv4Suffix = true
		} else {
			matched, _ := regexp.MatchString(`^[0-9a-fA-F]{1,4}$`, g)
			if !matched {
				return false
			}
		}
	}
	count := len(groups)
	if ipv4Suffix {
		count++
	}
	if hasCompression {
		return count <= 7
	}
	return count == 8
}

var maskStrRe = regexp.MustCompile(`^\d{1,3}$`)

// isValidIpCidr：sing-box netip 口径（段≤255/禁前导零/掩码合法/IPv6 结构）。
func isValidIpCidr(value string) bool {
	v := strings.TrimSpace(value)
	if v == "" {
		return false
	}
	slash := strings.Index(v, "/")
	addr := v
	var maskStr string
	hasMask := false
	if slash != -1 {
		addr = v[:slash]
		maskStr = v[slash+1:]
		hasMask = true
	}
	isV6 := strings.Contains(addr, ":")
	if hasMask {
		if !maskStrRe.MatchString(maskStr) {
			return false
		}
		limit := 32
		if isV6 {
			limit = 128
		}
		if atoiStrict(maskStr) > limit {
			return false
		}
	}
	if isV6 {
		return isStrictIpv6(addr)
	}
	return isStrictIpv4(addr)
}

// ruleIpCidrs：规则内全部 ipCidr 值（trim/去空，扫所有条件）。
func ruleIpCidrs(rule Rule) []string {
	out := []string{}
	for _, c := range core.RuleConditions(rule) {
		if c.Type != "ipCidr" {
			continue
		}
		for _, v := range c.Values {
			if t := strings.TrimSpace(v); t != "" {
				out = append(out, t)
			}
		}
	}
	return out
}

// ---- endpoint-routes.ts（desktop 消费子集；基础谓词复用根包）----

func isEndpointProtocol(protocol string) bool {
	p := strings.ToLower(protocol)
	return p == "wireguard" || p == "tailscale"
}

func meshAlwaysRoutesSubnets(server ServerConfig) bool {
	p := strings.ToLower(server.Protocol)
	if p == "wireguard" {
		if server.WireGuardSettings != nil && server.WireGuardSettings.AlwaysRouteSubnets != nil {
			return *server.WireGuardSettings.AlwaysRouteSubnets
		}
		return true
	}
	if p == "tailscale" {
		if server.TailscaleSettings != nil && server.TailscaleSettings.AlwaysRouteSubnets != nil {
			return *server.TailscaleSettings.AlwaysRouteSubnets
		}
		return true
	}
	return true
}

func shouldForceRouteSubnets(server ServerConfig, selectedServerID *string, ruleTargetedServerIDs map[string]bool) bool {
	if meshAlwaysRoutesSubnets(server) {
		return true
	}
	if selectedServerID != nil && server.ID == *selectedServerID {
		return true
	}
	return ruleTargetedServerIDs[server.ID]
}

type ruleTargetish interface {
	GetEnabled() bool
	GetAction() string
	GetTargetServerID() *string
}

// collectRuleTargetedServerIds：enabled && action==='proxy' && targetServerId 的 id 集。
func collectRuleTargetedServerIDs(customRules []Rule, appRules []AppRule) map[string]bool {
	ids := map[string]bool{}
	for _, r := range customRules {
		if r.Enabled && r.Action == "proxy" && r.TargetServerID != nil {
			ids[*r.TargetServerID] = true
		}
	}
	for _, r := range appRules {
		if r.Enabled && r.Action == "proxy" && r.TargetServerID != nil {
			ids[*r.TargetServerID] = true
		}
	}
	return ids
}

func meshForceRoutedServers(servers []ServerConfig, selectedServerID *string, ruleTargetedServerIDs map[string]bool) []ServerConfig {
	out := []ServerConfig{}
	for _, s := range servers {
		if shouldForceRouteSubnets(s, selectedServerID, ruleTargetedServerIDs) {
			out = append(out, s)
		}
	}
	return out
}

func meshForcedRouteCidrs(servers []ServerConfig) []string {
	all := []string{}
	for _, s := range servers {
		all = append(all, core.EndpointForcedRouteCIDRs(s)...)
	}
	return dedupe(all)
}

// isMeshNodeUnroutable：WG 关外网且无具体段（空 allowed_ips=FATAL）。
func isMeshNodeUnroutable(server ServerConfig) bool {
	if strings.ToLower(server.Protocol) == "wireguard" {
		return core.WireguardPeerAllowedIPs(server) == nil
	}
	return false
}

// meshSelectedExitFallsBackToDirect：选中「不承载全隧道的组网节点」时用户出口整体回退 direct。
func meshSelectedExitFallsBackToDirect(config *UserConfig) bool {
	if proxyModeLower(config) == "direct" {
		return false
	}
	var selected *ServerConfig
	for i := range config.Servers {
		if config.SelectedServerID != nil && config.Servers[i].ID == *config.SelectedServerID {
			selected = &config.Servers[i]
			break
		}
	}
	return selected != nil && isEndpointProtocol(selected.Protocol) && !core.MeshNodeCarriesFullTunnel(*selected)
}

func meshSystemSupportedOnPlatform(platform string) bool {
	return strings.ToLower(platform) != "win32"
}

// ---- direct-selection.ts ----

const directServerID = "__direct__"

func isDirectSelection(selectedServerID *string) bool {
	return selectedServerID != nil && *selectedServerID == directServerID
}

func resolveGlobalExitTag(selectedServerID *string, idToTagMap map[string]string) string {
	if isDirectSelection(selectedServerID) {
		return "direct"
	}
	if selectedServerID != nil {
		return idToTagMap[*selectedServerID]
	}
	return ""
}

// ---- runtime-policy.ts ----

func protectProxyQuic(config *UserConfig) bool {
	return config.ProxyMode != "direct" && len(config.Servers) > 0
}

// usesFakeIp：RUNTIME_POLICY.fakeIp 恒 true（应用托管策略，持久化开关不可覆盖）。
func usesFakeIp(config *UserConfig) bool { return true }

// ---- tun-defaults.ts ----

var platformDefaultStack = map[string]string{
	"darwin": "gvisor",
	"win32":  "gvisor",
	"linux":  "system",
}

var platformDefaultMtu = map[string]map[string]int{
	"darwin": {"system": 4064, "gvisor": 9000, "mixed": 4064},
	"win32":  {"system": 4064, "gvisor": 65535, "mixed": 4064},
	"linux":  {"system": 4064, "gvisor": 9000, "mixed": 4064},
}

func resolveTunStack(userStack string, platform string) string {
	if userStack == "" || userStack == "auto" {
		if s, ok := platformDefaultStack[platform]; ok {
			return s
		}
		return "system"
	}
	return userStack
}

// resolveTunMtu：显式正数原样；'auto'/缺省/非正 → (平台 × 栈) 映射。
func resolveTunMtu(userMtu any, platform string, stack string) int {
	if f, ok := mtuAsNumber(userMtu); ok && f > 0 {
		return int(f)
	}
	perPlatform, ok := platformDefaultMtu[platform]
	if !ok {
		perPlatform = platformDefaultMtu["linux"]
	}
	return perPlatform[stack]
}

func mtuAsNumber(v any) (float64, bool) {
	switch x := v.(type) {
	case float64:
		return x, true
	case int:
		return float64(x), true
	case nil:
		return 0, false
	}
	return 0, false
}

// ---- tun-interface.ts ----

const shadowvpnWinTunInterface = "shadowvpn-tun0"

var winTunIfaceRe = regexp.MustCompile(`^[A-Za-z0-9_-]{1,32}$`)

func resolveWinTunInterfaceName(config *UserConfig) string {
	custom := ""
	if config.TunConfig != nil {
		custom = strings.TrimSpace(config.TunConfig.InterfaceName)
	}
	if custom != "" && winTunIfaceRe.MatchString(custom) {
		return custom
	}
	return shadowvpnWinTunInterface
}

// ---- tun-route-exclude.ts ----

const tunExcludeV4MinPrefix = 8
const tunExcludeV6MinPrefix = 7

// normalizeTunExcludeCidr：裸 IP 补掩码；严格校验；拒 catch-all/过宽。
func normalizeTunExcludeCidr(raw string) string {
	t := strings.TrimSpace(raw)
	if t == "" {
		return ""
	}
	isV6 := strings.Contains(t, ":")
	cidr := t
	if !strings.Contains(t, "/") {
		if isV6 {
			cidr = t + "/128"
		} else {
			cidr = t + "/32"
		}
	}
	if !isValidIpCidr(cidr) {
		return ""
	}
	prefix := atoiStrict(cidr[strings.Index(cidr, "/")+1:])
	if prefix < 0 {
		return ""
	}
	minPfx := tunExcludeV4MinPrefix
	if isV6 {
		minPfx = tunExcludeV6MinPrefix
	}
	if prefix < minPfx {
		return ""
	}
	return cidr
}

type userTunExcludeResult struct {
	extra                []string
	droppedInvalid       int
	droppedMeshOverlap   []string
	droppedFakeipOverlap []string
	droppedOwnLanMac     []string
}

func computeUserTunExclude(platform string, userCidrs []string, meshCidrs []string, fakeipRanges []string, ownLanCidrs []string) userTunExcludeResult {
	normalized := []string{}
	droppedInvalid := 0
	for _, raw := range userCidrs {
		c := normalizeTunExcludeCidr(raw)
		if c == "" {
			droppedInvalid++
		} else {
			normalized = append(normalized, c)
		}
	}
	valid := dedupe(normalized)
	meshOverlap, meshDisjoint := partitionCidrsByOverlap(valid, meshCidrs)
	fakeipOverlap, fakeipDisjoint := partitionCidrsByOverlap(meshDisjoint, fakeipRanges)
	extra := fakeipDisjoint
	droppedOwnLanMac := []string{}
	if platform == "darwin" {
		var disjoint []string
		droppedOwnLanMac, disjoint = partitionCidrsByOverlap(extra, ownLanCidrs)
		extra = disjoint
	}
	return userTunExcludeResult{
		extra:                extra,
		droppedInvalid:       droppedInvalid,
		droppedMeshOverlap:   meshOverlap,
		droppedFakeipOverlap: fakeipOverlap,
		droppedOwnLanMac:     droppedOwnLanMac,
	}
}

var winBypassCarveGuard = []string{
	"127.0.0.0/8",
	"::1/128",
	"169.254.0.0/16",
	"fe80::/10",
	"224.0.0.0/4",
}

type winBypassExcludeResult struct {
	exclude           []string
	carvedMeshCidrs   []string
	meshSkippedOwnLan []string
}

func computeWinBypassExclude(bypassCidrs []string, engagedMeshCidrs []string, ownLanCidrs []string, fakeipRanges []string) winBypassExcludeResult {
	_, afterFakeip := partitionCidrsByOverlap(bypassCidrs, fakeipRanges)
	relevantMesh := []string{}
	for _, m := range dedupe(engagedMeshCidrs) {
		if cidrOverlapsAny(m, afterFakeip) {
			relevantMesh = append(relevantMesh, m)
		}
	}
	guard := append(append([]string{}, ownLanCidrs...), winBypassCarveGuard...)
	meshSkippedOwnLan, carveMesh := partitionCidrsByOverlap(relevantMesh, guard)
	if len(carveMesh) == 0 {
		return winBypassExcludeResult{exclude: afterFakeip, carvedMeshCidrs: []string{}, meshSkippedOwnLan: meshSkippedOwnLan}
	}
	return winBypassExcludeResult{
		exclude:           subtractCidrs(afterFakeip, carveMesh),
		carvedMeshCidrs:   carveMesh,
		meshSkippedOwnLan: meshSkippedOwnLan,
	}
}

// ---- app-rules-preset.ts / application-matching.ts ----

type appPreset struct {
	id               string
	processNames     []string
	processPaths     []string
	processPathRegex []string
}

// getAppPreset：仅自定义 presets（内建清单已移除，TS 同源）。
// 忠实 TS 怪癖：只透传 processPaths/processPathRegex——processNames/geositeTags/geoipTags
// 在 TS getAppPreset 构造中被静默丢弃（retired 数据），此处同样不带入。
func getAppPreset(appID string, customPresets []CustomAppPreset) *appPreset {
	for _, p := range customPresets {
		if p.ID == appID {
			return &appPreset{
				id:               p.ID,
				processPaths:     p.ProcessPaths,
				processPathRegex: p.ProcessPathRegex,
			}
		}
	}
	return nil
}

// applicationProcessMatchers：独立 OR 腿（process_name/process_path/process_path_regex 各一条）。
func applicationProcessMatchers(preset *appPreset) []map[string]any {
	rules := []map[string]any{}
	if preset == nil {
		return rules
	}
	if len(preset.processNames) > 0 {
		rules = append(rules, map[string]any{"process_name": strsToAnys(preset.processNames)})
	}
	if len(preset.processPaths) > 0 {
		rules = append(rules, map[string]any{"process_path": strsToAnys(preset.processPaths)})
	}
	if len(preset.processPathRegex) > 0 {
		rules = append(rules, map[string]any{"process_path_regex": strsToAnys(preset.processPathRegex)})
	}
	return rules
}

func strsToAnys(in []string) []any {
	out := make([]any, len(in))
	for i, s := range in {
		out[i] = s
	}
	return out
}

func intsToAnys(in []int) []any {
	out := make([]any, len(in))
	for i, n := range in {
		out[i] = n
	}
	return out
}

// ---- paths（path.join '/' 语义；语料经 normalizeSep 归一）----

func joinPath(parts ...string) string {
	return strings.Join(parts, "/")
}

func (h *Host) cachePath() string       { return joinPath(h.UserDataDir, "cache.db") }
func (h *Host) singboxLogPath() string  { return joinPath(h.UserDataDir, "singbox.log") }
func (h *Host) runtimeRulesDir() string { return joinPath(h.UserDataDir, "rules") }
func (h *Host) tailscaleStateDir(serverID string) string {
	return joinPath(h.UserDataDir, "tailscale", serverID)
}

// customRuleFileExists：外化规则文件是否已落盘（host 注入事实）。
func (h *Host) customRuleFileExists(fileName string) bool {
	if h.CustomRuleFiles == nil {
		return false
	}
	return h.CustomRuleFiles[fileName]
}

func (h *Host) validSRS(path string) bool {
	if h.ValidSRSFile == nil {
		return false
	}
	return h.ValidSRSFile(path)
}
