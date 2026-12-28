/**
 * sing-box DNS 配置生成 —— 从 ProxyManager.generateDnsConfig 抽出（SingBoxConfigBuilder 抽取 Phase 2 step 4）。
 * 纯函数：只读 config + 注入实例态（lanResolverForDns 值 / log 回调），不持有任何 ProxyManager 引用。
 * config 字节等价由 config-snapshot 网验证（DNS 进阶分支：自定义上游 / nodeResolver 档位 / bypassFakeIP /
 * enableIPv6 / dns-lan / win32 死环 已锁基线）。
 */

import * as path from 'path';
import type { UserConfig, Rule } from '../../shared/types';
import { parseDnsServerSpec, type ParsedDnsServer } from '../../shared/dns';
import { dedupe } from '../../shared/collections';
import { ruleConditions } from '../../shared/rules';
import { normalizeNeighborDomain, isSourceDeviceMatchSupported } from '../../shared/neighbor';
import { effectiveRegionRouting, localRegionGeo } from '../../shared/region-routing';
import {
  condMatcherFields,
  planCustomRule,
  customRuleFileBase,
  usesFakeIp,
  resolvesDestinationAhead,
} from './custom-rule-files';
import { getAppPreset } from '../../shared/app-rules-preset';
import { applicationProcessMatchers } from '../../shared/application-matching';
import { getCustomRulesDir } from '../utils/paths';
import {
  findBuiltin,
  getRuleSetRuntimeDir as getRuntimeRulesDir,
  isValidSrsFile,
} from './builtin-geo-rulesets';
import type {
  SingBoxDnsConfig,
  SingBoxDnsServer,
  SingBoxDnsRule,
  SingBoxEndpoint,
} from './singbox-config-types';
import {
  isIpv4Host,
  isIpv6Host,
  getNodeResolverTag,
  getDomesticResolverTag,
  DNS_NODE_RACE_TAG,
  effectiveCustomRules,
  effectiveAppRules,
  DOMESTIC_BANK_AND_STOCK_DOMAINS,
} from './singbox-config-helpers';
// fake-ip-filter 默认清单（captive→真实本地解析、ntp→真实 DoH）。单一真值在 shared，renderer 设置页可编辑清单 seed 共用。
// 启动必经规则、刻意硬编码不依赖远程 rule_set（防 404 FATAL）。用户编辑后存 config.fakeIpFilterList。
import {
  FAKEIP_FILTER_CAPTIVE_DOMAINS,
  FAKEIP_FILTER_NTP_SUFFIXES,
  FAKEIP_FILTER_NTP_STUN_KEYWORDS,
  FAKEIP_INET4_RANGE,
  FAKEIP_INET6_RANGE,
} from '../../shared/fakeip-filter';

/** 日志回调：注入 ProxyManager.logToManager（source 默认 'ProxyManager'）。 */
type DnsLogFn = (level: 'debug' | 'info' | 'warn' | 'error' | 'fatal', message: string) => void;

/** 域名 → [精确域名, `.域名`(后缀匹配)]：同时覆盖 exact 与 subdomain（sing-box domain_suffix 语义）。 */
const withDotPrefix = (d: string): string[] => [d, `.${d}`];

/**
 * FakeIP 合成应答下发给客户端的 TTL（秒）。不设时内核用 C.DefaultDNSTTL=600。
 * 理由全文见发射点（fakeip catch-all）的注释。
 *
 * **取 60 的前提**：地址回卷的根因已由上游 sing-box#4406 修复，该修复自 1.14.0-beta.14 起包含在内核里。
 * 本仓随包核版本以 `src/shared/core-manifest.json` 的 `bundledCoreVersion` 为准（此处不复写版本号——跨文件
 * 状态写进注释必然腐坏）；若随包核低于 beta.14，本值应回到 5 以补足保护强度。
 */
const FAKEIP_REWRITE_TTL = 60;

// P4b 内部预留 tag：tailscale 按名解析 DNS server 的固定 tag。不与节点 tag 撞车（节点 tag=节点显示名，
// 不会取此前缀；与 ProxyManager.usedTags 内置保留 tag 同理为内部固定 tag）。
const TS_NAME_DNS_TAG = 'dns-tailscale';

// selectedTailscaleEndpointTag 已删（根治 §3.5）：tailnet gate 放宽后由 tsResolveNode 内联 idToTagMap.get 定位，不再绑选中。

/** 内网 / 反向解析后缀（非 .local 组播）：内网域 .lan / .home.arpa + 反查 .arpa。 */
const INTERNAL_DNS_SUFFIXES = ['.arpa', '.lan', '.home.arpa'];

export function buildDnsConfig(
  config: UserConfig,
  selectedServerTag: string,
  lanResolverForDns: string | null,
  // id→唯一 tag 映射（buildIdToTagMap 单一真值）：tailscale 按名解析的 endpoint tag 直接读它，免重抄去重循环。
  idToTagMap: Map<string, string>,
  log: DnsLogFn,
  // issue #147：本地 race DNS server 端口（>0 = race 就绪）。生成 dns-node-race server（节点域名 domain_resolver/rule1
  // 指它，getNodeResolverTag）。=0（off/起失败/snapshot/preflight）不生成，节点域名走单上游（getNodeResolverTag 同步降级）。
  raceServerPort = 0,
  // 根治 §3.5：本轮实际发射的 endpoint（buildOutbounds 产出）。tailnet 按名解析 gate 用它确认目标 TS endpoint 已发射，
  // 避免引用未发射 endpoint 致 FATAL。缺省 []（snapshot/preflight 等无 endpoint 上下文 → tailnet 解析不生成）。
  pendingEndpoints: SingBoxEndpoint[] = [],
  // §15 主核测速探测池：K 个 dns-probe-exit-k server + K 条 inbound 键控 rule 的端口数（allocateProbePorts 3+K）。
  // 空/缺省=不注入池（FakeIP/R1 路径字节不变，回退临时核）。
  probePoolPorts: number[] = [],
  // V37 出口伴测 / 出口 IP 探测（probe-proxy-in）端口（>0=就绪）：生成 dns-probe-exit-proxy server(223.5.5.5 DoH:443,
  // detour=proxy-selector) + inbound 键控 rule，把探测目标域名解析绕过 S0/S1、穿当前出口隧道解析（解析视角=出口 geo 正确），
  // 且 transport(DoH/TCP)+resolver(China-reachable) 全栈通（治 WG/WARP 伴测无值 · 不踩 TS-exit UDP 弱腿 · 不踩大陆出口
  // dns.google 超时）。null/缺省=不注入（无 probe-proxy-in）。
  probeProxyPort: number | null = null
): SingBoxDnsConfig {
  const proxyMode = (config.proxyMode || 'smart').toLowerCase();
  const enterpriseResolver = (tag: string, id?: string | null): SingBoxDnsServer | undefined => {
    if (proxyMode === 'direct') return undefined;
    const port = config.servers.find((node) => node.id === id)?.enterpriseSettings?.dnsPort;
    return port && Number.isInteger(port) && port > 0 && port <= 65535
      ? { tag, type: 'udp', server: '127.0.0.1', server_port: port }
      : undefined;
  };

  // 获取用户 DNS 配置，不存在则使用默认值
  const userDnsConfig = config.dnsConfig || {
    domesticDns: 'https://doh.pub/dns-query',
    foreignDns: 'https://dns.google/dns-query',
  };

  // TUN 模式强制开启 FakeIP：不少机场对纯 IP（非域名）连接会拒绝或返回无效证书/拦截页；FakeIP 让 sing-box 用内部
  // cache 把假 IP 还原成真域名再转发给代理节点，避开该封杀。单一真值：与 custom-rule-files.usesFakeIp 同源（外化判定一致，避免漂移）。
  const enableFakeIp = usesFakeIp(config);
  // #347：拨号前解析目的域名是否生效（决定是否发出口影子规则）。单一真值在 custom-rule-files。
  const resolveAhead = resolvesDestinationAhead(config);

  // 用户自定义 DNS：解析 domesticDns/foreignDns（https DoH / tls DoT / udp / 裸 IP），非法或空回退默认并告警。
  const DEFAULT_DOMESTIC: ParsedDnsServer = {
    type: 'https',
    server: 'doh.pub',
    port: 443,
    path: '/dns-query',
    isDomain: true,
  };
  const DEFAULT_FOREIGN: ParsedDnsServer = {
    type: 'https',
    server: 'dns.google',
    port: 443,
    path: '/dns-query',
    isDomain: true,
  };
  const domestic = parseDnsServerSpec(userDnsConfig.domesticDns) ?? DEFAULT_DOMESTIC;
  const foreign = parseDnsServerSpec(userDnsConfig.foreignDns) ?? DEFAULT_FOREIGN;
  if (userDnsConfig.domesticDns && !parseDnsServerSpec(userDnsConfig.domesticDns)) {
    log('warn', `国内 DNS 无法解析，已回退默认 doh.pub: ${userDnsConfig.domesticDns}`);
  }
  if (userDnsConfig.foreignDns && !parseDnsServerSpec(userDnsConfig.foreignDns)) {
    log('warn', `境外 DNS 无法解析，已回退默认 dns.google: ${userDnsConfig.foreignDns}`);
  }
  // 由解析结果构造 dns server：域名型 DNS 需 domain_resolver 引导解析；DoH 带 path；remote 走代理 detour。
  const buildUserDns = (tag: string, p: ParsedDnsServer, detour?: string): SingBoxDnsServer => ({
    tag,
    type: p.type,
    server: p.server,
    server_port: p.port,
    ...(p.type === 'https' ? { path: p.path || '/dns-query' } : {}),
    ...(p.isDomain ? { domain_resolver: 'dns-bootstrap' } : {}),
    ...(detour ? { detour } : {}),
  });

  // sing-box 1.13+ 新格式：每个 server 必须有显式 type 字段。
  // 关键架构：Win TUN 下 svchost 系统 DNS 若配置为公网 IP，type:'local'(getaddrinfo) 的查询会被 TUN 劫持回自身形成
  // 死循环；且需避免 UDP 53 屏蔽（223.5.5.5 UDP 曾有此缺陷）。故用 DoH IP Bootstrap（dns-bootstrap）：向 223.5.5.5:443
  // 直发 DoH 包，靠 route 规则把该地址直连放行绕过 TUN（非 DNS detour，见 generateRouteConfig）。关键路径（节点域名 /
  // doh.pub / default_domain_resolver）均以它为 resolver，免疫 UDP 53 限速/劫持/投毒。
  const dnsServers: SingBoxDnsServer[] = [
    {
      // 引导解析（DoH over IP）：关键路径的解析器。server 已是 IP，无需 domain_resolver。
      // 相比 UDP 53，对运营商的 UDP 53 限速/劫持/投毒免疫，避免节点域名解析失败导致断流。
      tag: 'dns-bootstrap',
      type: 'https',
      server: '223.5.5.5',
      server_port: 443,
      path: '/dns-query',
    },
    {
      // 节点域名解析器可选档（#57，DNSPod IP-DoH）：向 1.12.12.12:443 直接发 DoH 包。
      // 与 dns-bootstrap 同为 IP-based DoH（免疫 UDP 53 限速/劫持）、靠 route 把 1.12.12.12:443 直连放行绕过 TUN。
      // 仅当用户把节点域名解析器切到「DNSPod」或 system 档（TUN 下 rule ctx 防递归）时被引用；
      // 恒加进 servers——未被引用的 server sing-box 不会主动连接，零成本，避免按档增删 server 破坏热切换 tag 稳定性。
      tag: 'dns-node',
      type: 'https',
      server: '1.12.12.12',
      server_port: 443,
      path: '/dns-query',
    },
    {
      // 兼容性和兜底的系统 DNS
      tag: 'dns-local',
      type: 'local',
    },
    // 国内直连 DNS（用户可自定义，默认 doh.pub DoH）
    buildUserDns('dns-domestic', domestic),
    // 远程代理 DNS（用户可自定义，默认 dns.google DoH）。必须走代理 detour，
    // 否则在境内直接发起会因 GFW 拦截/污染导致 FakeIP 映射失败或 TTL 极短产生大量无效解析。
    enterpriseResolver('dns-remote', config.selectedServerId) ??
      buildUserDns('dns-remote', foreign, selectedServerTag),
  ];

  // §15 主核测速探测池 DNS server：K 个 dns-probe-exit-k（**223.5.5.5 over DoH:443**，detour=probe-selector-k）。端点
  // （WG/WARP/TS）经 probe-in-k 测速时目标域名 dial 解析穿被测节点隧道 → AliDNS ECS 按出口地理返 IP（geo 正确）。
  // §17.6：transport 从 udp:53 换 DoH:443——与伴测 dns-probe-exit-proxy(§17.5) 同解，治 **TS 池测速超时**（udp 出 tsnet
  //   userspace gVisor 是弱腿，真机实证 TS 卡片/分组/全部测速全超时；DoH/TCP 穿 tsnet 可达，D1 伴测已证）。223.5.5.5
  //   China-reachable + DoH 对 WG/WARP 亦通（D3 WARP 伴测 DoH 已证），取代原 udp（镜像临时核 dns-exit，仅 WG/WARP proven、
  //   死 TS）。恒加进 servers（仅池就绪时），未被引用的 server 核不主动连接、零成本；被引用由下方 inbound 键控 rule 承担。
  for (let k = 0; k < probePoolPorts.length; k++) {
    dnsServers.push({
      tag: `dns-probe-exit-${k}`,
      type: 'https',
      server: '223.5.5.5',
      server_port: 443,
      path: '/dns-query',
      detour: `probe-selector-${k}`,
    });
  }

  // V37 出口伴测 / 出口 IP 探测专用出口 DNS（§17.5）：**223.5.5.5 over DoH:443**，detour=selectedServerTag(proxy-selector，
  // 随热切换跟当前节点)。使探测目标域名穿当前出口隧道解析、AliDNS ECS 按出口 geo 返可达 IP。选 223.5.5.5-DoH 的第一性：
  //   · China-reachable：治大陆出口（Dalutone 等，真机实证 dns.google 8.8.4.4:443 穿大陆 context deadline exceeded 16s → 检测超时）；
  //   · TCP/DoH：穿 tsnet userspace gVisor 可达（治 TS-exit——udp 53 出 tsnet 是弱腿；DoH:443/TCP 真机实证 75ms 通）；
  //   · 与 dns-bootstrap 同为 IP-DoH proven 形态（server 已是 IP、无需 domain_resolver）。
  // 取代历史两个半解：§17.1 udp-223.5.5.5(死 TS) 与 §17.4 段A dns-remote=dns.google(死大陆)。仅 probe-proxy-in 就绪时注入。
  // 门控依赖不变量：此 server + 下方 rule 引用 probe-proxy-in 入站，而该入站由 inbounds/route builder 以 (probeDirectPort
  //   && probeProxyPort) 双门控创建。二者恒 co-assigned（allocateProbePorts 对 3 端口原子赋值/清空）→ 单查 probeProxyPort
  //   足够、不会 emit 引用不存在入站的 rule。若未来解耦端口分配，此处须同步改双门控。
  if (probeProxyPort) {
    dnsServers.push({
      tag: 'dns-probe-exit-proxy',
      type: 'https',
      server: '223.5.5.5',
      server_port: 443,
      path: '/dns-query',
      detour: selectedServerTag,
    });
  }

  // issue #147：race on + server 就绪 → 本地 race DNS server。节点域名 domain_resolver / rule1 经 getNodeResolverTag
  // 指 dns-node-race；多上游并发 race 在 server 内部，内核经它拿多 A → DialSerial 逐 IP 重试。127.0.0.1 loopback
  // 不进 TUN、口非 53 不被 hijack。raceServerPort=0（off/未就绪/snapshot）不生成，getNodeResolverTag 同步走单上游、不悬空引用。
  if (raceServerPort > 0 && config.dnsConfig?.resolveNodeDomainsAhead !== false) {
    dnsServers.push({
      tag: DNS_NODE_RACE_TAG,
      type: 'udp',
      server: '127.0.0.1',
      server_port: raceServerPort,
    });
  }

  // P6 局域网网关：local DNS server 邻居解析（sing-box 1.14 neighbor_domain）——对这些后缀的单标签短名
  // （如 nas.lan）走局域网邻居解析（主机名→IP），实现「按局域网设备短名访问」。内核硬限界（实证 alpha.32）：
  //   · 每条须以 '.' 开头（normalizeNeighborDomain 归一化，否则 init FATAL）；· 仅 type:'local' server 支持；
  //   · 平台限 Linux/macOS（与 source_mac/hostname 同 neighbor 子系统）。
  // 仅当用户配置了 neighborDomains 且平台支持时附到 dns-local（缺省=空，配置字节零变化、snapshot 零回归）。
  if (isSourceDeviceMatchSupported(process.platform)) {
    const neighborDomains = Array.from(
      new Set(
        (config.tunConfig?.neighborDomains || [])
          .map((d) => normalizeNeighborDomain(d))
          .filter((d): d is string => !!d)
      )
    );
    if (neighborDomains.length > 0) {
      const local = dnsServers.find((s) => s.tag === 'dns-local');
      if (local) {
        local.neighbor_domain = neighborDomains;
        log('info', `local DNS 邻居解析后缀: ${neighborDomains.join(', ')}`);
      }
    }
  }

  if (enableFakeIp) {
    dnsServers.push({
      // FakeIP 服务器：返回虚假 IP，由 sniff 识别真实域名
      tag: 'fakeip',
      type: 'fakeip',
      inet4_range: FAKEIP_INET4_RANGE,
      // §B：开 IPv6 才给 FakeIP 分配 v6 段（双栈外观：客户端拿到假 AAAA、可用 v6 路径连本机 TUN）；关 IPv6 则不分配
      //   → fakeip 对 AAAA 无段可分配即返空（真机实测：无需改规则 query_type），配合下方 strategy=ipv4_only 客户端纯 v4，
      //   杜绝"双栈站 + 节点无 v6"时浏览器试 v6 失败致 ERR_CONNECTION_CLOSED。
      // v6 段取 2001:2::/48（RFC 5180 benchmarking，IANA 永久保留、全网不可路由）：Chromium LNA 地址空间表
      //   （ip_address_space_util.cc 的 NonPublicAddressSpaceMap）把文档段 2001:db8::/32 与 ULA(fc00::/7) 都判 local、
      //   benchmarking 段不在表内=public → 与 v4 假段 198.18/15 同为 public，同页面两族假 IP 不地址空间分裂，public
      //   initiator 取假 v6 子资源不触发 net::ERR_BLOCKED_BY_LOCAL_NETWORK_ACCESS_CHECKS 整批拦截。假 IP 仅本机占位、
      //   真实连接由出口节点反查域名后建立，假 v4/假 v6 对可达性无差别。详见 shared/fakeip-filter。
      ...(config.enableIPv6 ? { inet6_range: FAKEIP_INET6_RANGE } : {}),
    });
  }

  // 方案B：DNS 接管把系统 DNS 改成公网 8.8.8.8 后，dns-local(type:local) 解不了内网域名(.lan/.home.arpa/内网域)、
  // 反查(.arpa) 与 captive portal。接管激活且读到内网 LAN 解析器(私网 IPv4)时，建 dns-lan 把这些域名重定向到它解析。
  // type:'udp' 直指 lanResolverForDns（启动时接管**前**实测的 DHCP 解析器 IP）：
  //   ① 不依赖系统 resolver（接管把系统 DNS 改成受控 IP 也不影响，仍拿真实 LAN DNS，优于 type:local）；
  //   ② 私网 IP 经 rule C 直连放行，不经 route hijack（rule C 退化为首跳冗余兜底）；
  //   ③ **弃用 type:'dhcp'（2026-10-30 真机实证）**：dhcp 传输每次重取都要对网关发 DHCP DISCOVER，校园网
  //      对已租约客户端的重发现基本不应答——单日日志「初次成功 3 次、重取超时 103 次」，核启动数秒后 dns-lan
  //      即死（fetch DNS servers: context deadline exceeded），内网专属域名 NXDOMAIN、split-horizon 域名拿到
  //      公网假答案（ai.cuhk.edu.cn→公网边缘 IP），用户内网 API 反复中断。直读 DHCP lease（ipconfig getoption/
  //      netsh/resolvectl）不受该限制——lanResolverForDns 就是这么来的。换网跟随由链路变化 watcher 的
  //      LAN 解析器漂移检测补上（检测到新网络解析器变化 → 重生成配置并去抖重启核，见 ProxyManager reconcile 腿）。
  //   lanResolver 探测仍保留：决定是否建 dns-lan(无 LAN 解析器=无内网 DNS) + rule C 放行。
  const lanResolver = lanResolverForDns;
  if (lanResolver) {
    dnsServers.push({ tag: 'dns-lan', type: 'udp', server: lanResolver, server_port: 53 });
  }
  // Q1 死循环防护（**仅 Windows**）：Win TUN 的 strict_route(WFP) 把所有 :53 逼进 TUN；type:local 经 svchost(Win DNS
  // 客户端，不在 route 直连进程白名单)发出的查询 → 进 TUN → hijack-dns → 命中 dns-local 规则 → 又 svchost → ∞。
  // **死环源于 strict_route + type:local 本身，与系统 DNS 是否被改无关**（Win setDns 已收敛 no-op，见 SystemDnsManager）。
  // macOS 安全(dns-local→mDNSResponder，在直连白名单，查询不被 hijack)；Linux 不接管。故仅 Win 下把会落 type:local 的
  // unicast 域名改路由：银行公网→dns-domestic、内网/反查/captive→dns-lan(有 LAN 解析器)否则 dns-domestic。
  // .local 走 mDNS/LLMNR 组播(不发 unicast)，留 dns-local。
  // winLoopRisk 解耦（T2）：死环源于 Win strict_route(WFP) + type:local 本身，与系统 DNS 是否被改无关（Win
  // setDns 收敛 no-op，见 SystemDnsManager）→ 按「Win + TUN」恒判，不以任何 DNS 开关为代理键。
  // ⚠️ 真机待验（推理可判但 DNS 运行期须实证）：Win + TUN 下 nslookup 内网/银行域名走 dns-domestic
  //    不成环、内网 NXDOMAIN 不挂。
  const winLoopRisk = process.platform === 'win32' && config.proxyModeType === 'tun';
  // 内网/反查/captive 解析器：优先 dns-lan(直连放行的 LAN IP)；无则 Win 退 dns-domestic(避免 type:local 死环、
  // 内网域名 NXDOMAIN 但不挂)，非 Win 退 dns-local(系统解析器=真实 LAN，正常)。
  const internalResolverTag = lanResolver ? 'dns-lan' : winLoopRisk ? 'dns-domestic' : 'dns-local';
  // 银行/U盾公网域名解析器：仅 Win 改 dns-domestic 绕死环；其余 dns-local（mac 经 mDNSResponder 直连解公网正常）。
  const bankResolverTag = winLoopRisk ? 'dns-domestic' : 'dns-local';

  // 直连去向域名解析 · split-horizon 内网修复（真机实证：ai.cuhk.edu.cn 开代理即断）：
  // 校园/企业内网域名只在接入网 LAN 解析器上有内网答案（ai.cuhk.edu.cn→10.20.232.122），公共 DNS 给的是
  // 公网边缘（真机 curl 对照：公共答案 302 SSO 重定向、内网 IP 401 内网网关）。直连投影/影子原取
  // getDomesticResolverTag（race on → dns-node-race 公共 DoH 竞速），隧道内直连域名被解析去错误服务器。
  // 修复：有 LAN 解析器（lanResolverForDns 非空 → 已建 dns-lan=udp 直指接管前实测的 DHCP 解析器，
  // 不受 DNS 接管影响）时，直连域名先问 dns-lan，**答案为私网地址才采纳**（内网存在 = split-horizon 实锤）；否则退回
  // 境内解析器。不能整条换成 dns-lan：内网解析器可能对被墙域投毒、对企业域名白名单外的域 NXDOMAIN，
  // evaluate + match_response(私网 CIDR) 的条件采纳与 pushAutomaticCountryDns 是同一对动作语义。
  // 无 LAN 解析器维持原样（单条境内解析器，字节不变）。dial-time lookup 与 route resolve 都经 dns.rules
  // 首命中，故三元组对两条解析路径同时生效。
  const DIRECT_PRIVATE_ANSWER_CIDRS = [
    '10.0.0.0/8',
    '172.16.0.0/12',
    '192.168.0.0/16',
    '100.64.0.0/10',
    '127.0.0.0/8',
    '169.254.0.0/16',
    'fc00::/7',
    'fe80::/10',
    '::1/128',
  ];
  const directExitDnsRules = (
    matcher: Record<string, unknown>,
    withQueryType: boolean
  ): SingBoxDnsRule[] => {
    const queryType = withQueryType ? { query_type: ['A', 'AAAA'] as const } : {};
    if (!lanResolver) {
      return [
        {
          ...matcher,
          ...queryType,
          server: getDomesticResolverTag(config, 'dns-domestic'),
        } as unknown as SingBoxDnsRule,
      ];
    }
    return [
      {
        ...matcher,
        ...queryType,
        action: 'evaluate',
        server: 'dns-lan',
        timeout: '2s',
      } as unknown as SingBoxDnsRule,
      {
        match_response: true,
        ip_cidr: DIRECT_PRIVATE_ANSWER_CIDRS,
        action: 'respond',
      } as unknown as SingBoxDnsRule,
      {
        ...matcher,
        ...queryType,
        server: getDomesticResolverTag(config, 'dns-domestic'),
      } as unknown as SingBoxDnsRule,
    ];
  };

  // 企业节点专属 DNS 解析器（loopback UDP dnsPort）：同一节点复用同一 tag，避免重复 server / tag 冲突。
  const enterpriseDnsTags = new Map<string, string>();
  const ensureEnterpriseDnsServer = (serverId?: string | null): string | undefined => {
    if (!serverId || proxyMode === 'direct') return undefined;
    const cached = enterpriseDnsTags.get(serverId);
    if (cached) return cached;
    const port = config.servers.find((node) => node.id === serverId)?.enterpriseSettings?.dnsPort;
    if (!port || !Number.isInteger(port) || port < 1 || port > 65535) return undefined;
    const tag = `dns-enterprise-${serverId}`;
    if (!dnsServers.some((server) => server.tag === tag)) {
      dnsServers.push({ tag, type: 'udp', server: '127.0.0.1', server_port: port });
    }
    enterpriseDnsTags.set(serverId, tag);
    return tag;
  };
  // 自定义 proxy 规则 DNS 解析器：企业目标走节点专属 loopback 解析器，其余走 rule-sel-<id> 隧道解析器。
  const ensureCustomRuleProxyDnsServer = (rule: Rule): string => {
    const enterpriseTag = ensureEnterpriseDnsServer(rule.targetServerId ?? config.selectedServerId);
    if (enterpriseTag) return enterpriseTag;
    const server = `dns-rule-${rule.id}`;
    if (!dnsServers.some((item) => item.tag === server)) {
      dnsServers.push(buildUserDns(server, foreign, `rule-sel-${rule.id}`));
    }
    return server;
  };

  const dnsConfig: SingBoxDnsConfig = {
    servers: dnsServers,
    rules: [],
    // 默认使用国内 DNS 解析
    final: 'dns-domestic',
    // §B strategy 随 enableIPv6 收敛:
    //  - 开 IPv6 → prefer_ipv4(允许 AAAA,IPv6-only 目标/CDN v6 优选可达;有 v6 时 v6 可能被系统选用)。
    //  - 关 IPv6 → ipv4_only(抑制 AAAA,客户端只拿 A)→ 杜绝"双栈站 + 节点无 v6"时浏览器试 v6 失败致
    //    ERR_CONNECTION_CLOSED(#57:TUN 本地握手骗过 Happy Eyeballs、不回落 v4)。关 IPv6 即明示放弃 v6,
    //    IPv6-only 目标不可达是该选择的预期代价(故不再有当初移除 ipv4_only 的顾虑——那是 v6 开着时的副作用)。
    strategy: config.enableIPv6 ? 'prefer_ipv4' : 'ipv4_only',
    // 关 FakeIP：补 reverse_mapping，让无 SNI/ECH 的连接也能用 DNS 反查域名做路由匹配（不改节点收 IP 事实，见设计 T3）。
    // 开 FakeIP 时不加（FakeIP 本身已提供域名↔假 IP 的双向映射）。
    ...(enableFakeIp ? {} : { reverse_mapping: true }),
    // P2b 乐观 DNS 缓存（1.14 顶层 dns.optimistic）：仅开关 true 时下发，关时省略保持配置字节不变（snapshot 零回归）。
    // 过期先返旧值后台刷新降尾延迟（schema 实证：dns.optimistic 接受 boolean）。
    ...(userDnsConfig.optimisticCache === true ? { optimistic: true } : {}),
    // P2c DNS 查询超时（1.14 顶层 dns.timeout，Go duration 字符串）：仅有效正毫秒时下发 "<n>ms"，未设/非法省略用核默认。
    // sanitize（ConfigManager.validateConfig）已保证落盘值为 1..60000 的有限正整数；此处再防御性校验避免 emit "0ms"/NaN。
    ...(typeof userDnsConfig.dnsTimeoutMs === 'number' &&
    Number.isFinite(userDnsConfig.dnsTimeoutMs) &&
    userDnsConfig.dnsTimeoutMs > 0
      ? { timeout: `${Math.round(userDnsConfig.dnsTimeoutMs)}ms` }
      : {}),
  };
  const dnsRules: SingBoxDnsRule[] = [];

  // 代理服务器域名必须使用真实 DNS 解析（避免 FakeIP 劫持产生死循环）。
  // #57 rule1 全量化：遍历【全部】节点的 address + tlsSettings.serverName（过滤 IP 字面量），而非仅当前选中节点——
  //   修热切换 query 侧缺口：原先只含 selectedServer，热切换到其它节点后该节点域名查询会落 FakeIP/dns-local。
  // 去掉过宽的 domain_keyword（exact domain + suffix 已对节点域名全覆盖，keyword 易误伤同名子串）。
  // server 取 getNodeResolverTag(config,'rule')：auto 忠实回 dns-domestic（doh.pub DoH，与基线一致，
  //   不随 dial 的 dns-bootstrap 统一）；dnspod=dns-node；TUN+system 强制 dns-node 防递归。
  const nodeDomains = Array.from(
    new Set(
      config.servers.flatMap((s) => {
        const ds: string[] = [];
        if (s.address) ds.push(s.address);
        if (s.tlsSettings?.serverName) ds.push(s.tlsSettings.serverName);
        return ds;
      })
    )
  ).filter((d) => !!d && !isIpv4Host(d) && !isIpv6Host(d));
  if (nodeDomains.length) {
    // 观测：超大订阅下 rule1 域名规模（不设上限，trie 匹配千级无压力；异常膨胀时据此定位）。
    log('info', `DNS rule1 节点域名规则: ${nodeDomains.length} 个域名`);
    dnsRules.push({
      domain: nodeDomains,
      domain_suffix: nodeDomains.flatMap((d) => [d, `.${d}`]),
      server: getNodeResolverTag(config, 'rule'),
    } as SingBoxDnsRule);
  }

  // 处理基础 DNS 服务的地址解析，确保它们走引导解析器（含用户自定义的 DoH 域名）
  const bootstrapDomains = ['doh.pub', 'dns.google', 'cloudflare-dns.com', 'one.one.one.one'];
  if (domestic.isDomain) bootstrapDomains.push(domestic.server);
  if (foreign.isDomain) bootstrapDomains.push(foreign.server);
  dnsRules.push({
    domain: dedupe(bootstrapDomains),
    // 根治 §3.6：DoH server 自身域名解析统一用 dns-bootstrap（IP-DoH 抗 UDP53 劫持），删原 dns-bootstrap-udp 历史残留
    // （明文 UDP53，违背同段「引入 IP-DoH 避免 UDP53」自定设计；删前全仓库唯一消费点即此）。
    server: 'dns-bootstrap',
  } as SingBoxDnsRule);

  // 解决 mDNS 和本地反向解析导致的 context deadline exceeded 超时问题。
  // 方案B + Q1：内网/反查 → internalResolverTag、银行 → bankResolverTag、.local 恒 dns-local（组播安全）。
  // 三者全为 dns-local（即非 dns-lan、非 Win+takeover）→ 合并回原单条规则，byte-diff 零变化（Linux baseline/系统代理/
  // 关接管均走此路）。否则拆三条（mac/Win 有 LAN 解析器，或 Win+takeover 无 LAN 解析器）。
  if (internalResolverTag === 'dns-local' && bankResolverTag === 'dns-local') {
    dnsRules.push({
      domain_suffix: ['.local', ...INTERNAL_DNS_SUFFIXES, ...DOMESTIC_BANK_AND_STOCK_DOMAINS],
      server: 'dns-local',
    } as SingBoxDnsRule);
  } else {
    dnsRules.push({ domain_suffix: ['.local'], server: 'dns-local' } as SingBoxDnsRule);
    dnsRules.push({
      domain_suffix: [...DOMESTIC_BANK_AND_STOCK_DOMAINS],
      server: bankResolverTag,
    } as SingBoxDnsRule);
    dnsRules.push({
      domain_suffix: INTERNAL_DNS_SUFFIXES,
      server: internalResolverTag,
    } as SingBoxDnsRule);
  }

  // ── 出口 → 解析器的单一真值（#347）────────────────────────────────────────────────────────────
  // 不变量：**解析器必须与该域名的实际出口一致**。出口=代理 ⇒ 经隧道解析（dns-remote 带 detour=选中节点，
  // 解析视角=出口位置，geo 不劣化且境内递归的投毒触不到）；出口=直连 ⇒ 境内解析器。
  // 违反它的后果就是 #347 那一类：境内视角解析出的地址被原样送进隧道，或反过来隧道视角的地址走直连。
  // 分流是否二分由 route 侧同一门控决定（singbox-route-builder：`proxyMode === 'smart' && region.enabled`）：
  //   · smart + region 开 ⇒ 二分（region-local geo → 境内 / 其余 → 隧道），reverse（回国）时两侧互换；
  //   · global 或 smart+region 关 ⇒ route 侧无 geo 块、恒 final=代理 ⇒ 恒隧道，**不得**再发 region-local 那条。
  // 自 R1 影子规则块上提至此，供 fake-ip-filter / bypassFakeIP / 出口影子规则 / R1 四处复用，杜绝四份漂移。
  const fakeipRegion = effectiveRegionRouting(config);
  const fakeipSplitActive = proxyMode === 'smart' && fakeipRegion.enabled;
  // fail-closed：引用 region geo rule_set 前须本地 .srs 存在（悬空 rule_set 会令 sing-box FATAL）。
  // 仅 FakeIP 路径需要，关 FakeIP 时不做 stat（保持「这条路根本不跑」的零副作用）。
  const fakeipLocalGeo = enableFakeIp
    ? localRegionGeo(fakeipRegion).geosite.filter((tag) => {
        const fileName = findBuiltin(tag)?.fileName ?? `${tag}.srs`;
        return isValidSrsFile(path.join(getRuntimeRulesDir(), fileName));
      })
    : [];
  const fakeipLocalResolver = fakeipRegion.reverse
    ? 'dns-remote'
    : getDomesticResolverTag(config, 'dns-domestic');
  // split 不生效时出口恒是代理 → fallthrough 恒隧道。原实现无模式门控，global+reverse 下会错误地给 dns-domestic。
  const fakeipFallthroughResolver =
    fakeipSplitActive && fakeipRegion.reverse ? 'dns-domestic' : 'dns-remote';
  // Query local DNS first, accept the evaluated answer only when its IP belongs to the detected country.
  // Otherwise obtain the answer through the proxy resolver. No hostname brand or TLD guesses.
  const pushAutomaticCountryDns = (): void => {
    if (!fakeipSplitActive || !fakeipRegion.automatic) return;
    const tag = localRegionGeo(fakeipRegion).geoip[0];
    if (!tag || !isValidSrsFile(path.join(getRuntimeRulesDir(), `${tag}.srs`))) return;
    dnsRules.push(
      {
        query_type: ['A', 'AAAA'],
        action: 'evaluate',
        server: getDomesticResolverTag(config, 'dns-domestic'),
        timeout: '2s',
      },
      { match_response: true, rule_set: tag, action: 'respond' }
    );
  };

  // fake-ip-filter 默认清单（仅 FakeIP 开启时有意义；config.fakeIpFilter === false 可关）：NTP/STUN/Captive 等
  // 在 FakeIP 下会坏的域名 → 在 fakeip catch-all 之前命中、改走真实解析器，绕过 FakeIP。内联硬编码、无下载依赖。
  if (enableFakeIp && config.fakeIpFilter !== false) {
    if (config.fakeIpFilterList === undefined) {
      // 默认（未编辑）：与历史逐字节一致。captive→internalResolverTag（接入网/LAN 解析器反映真实本地网络，
      // 否则系统误判断网/锁屏登录卡死）；ntp/stun→dns-domestic（真实 DoH，校时与 P2P 需真实 IP）。
      dnsRules.push({
        domain: FAKEIP_FILTER_CAPTIVE_DOMAINS,
        server: internalResolverTag,
      } as SingBoxDnsRule);
      dnsRules.push({
        domain_suffix: FAKEIP_FILTER_NTP_SUFFIXES.flatMap(withDotPrefix),
        domain_keyword: FAKEIP_FILTER_NTP_STUN_KEYWORDS,
        server: 'dns-domestic',
      } as SingBoxDnsRule);
    } else {
      // 用户编辑过的清单：内置 captive 域名仍→internalResolverTag（保 captive 检测正确）；其余按**出口**选解析器。
      // ntp/stun 关键字（裸子串、非域名清单项）始终兜底保留。
      // #347：others 桶原恒 dns-domestic。用户往清单里加境外域名（本 issue 报告者的清单里就有 telegram CDN、
      // wise.com、mapbox.com 等）时，「不要假 IP、给我真实 IP」的诉求被境内递归的投毒答案满足 → 拿到 decoy 再
      // 送进隧道。captive/ntp/stun 三桶不动：它们要的是**本地网络视角**（断网检测/校时/打洞），不是出口视角。
      const captiveSet = new Set<string>(FAKEIP_FILTER_CAPTIVE_DOMAINS);
      const captive = config.fakeIpFilterList.filter((d) => captiveSet.has(d));
      const others = config.fakeIpFilterList.filter((d) => !captiveSet.has(d));
      if (captive.length > 0) {
        dnsRules.push({ domain: captive, server: internalResolverTag } as SingBoxDnsRule);
      }
      if (others.length > 0) {
        const otherSuffixes = others.flatMap(withDotPrefix);
        if (proxyMode === 'direct') {
          // direct 模式出口恒直连（且该模式压根不发 fakeip catch-all，本块只是兼容残留）→ 保持境内，零 delta。
          dnsRules.push({
            domain_suffix: otherSuffixes,
            server: 'dns-domestic',
          } as SingBoxDnsRule);
        } else {
          // 与 R1 影子规则同一口径。两键并存（domain_suffix + rule_set）在 sing-box 是 AND 语义；
          // localGeo 为空（.srs 缺失）时自动只剩隧道腿 = fail-closed，不会退化成「全部境内」。
          if (fakeipSplitActive && fakeipLocalGeo.length > 0) {
            dnsRules.push({
              domain_suffix: otherSuffixes,
              rule_set: fakeipLocalGeo.length === 1 ? fakeipLocalGeo[0] : fakeipLocalGeo,
              server: fakeipLocalResolver,
            } as unknown as SingBoxDnsRule);
          }
          dnsRules.push({
            domain_suffix: otherSuffixes,
            server: fakeipFallthroughResolver,
          } as SingBoxDnsRule);
        }
      }
      dnsRules.push({
        domain_keyword: FAKEIP_FILTER_NTP_STUN_KEYWORDS,
        server: 'dns-domestic',
      } as SingBoxDnsRule);
    }
  }

  // DNS follows the same installed-application policy, even when resolve-ahead is disabled.
  // A fixed app node also resolves through its own selector, never through the unrelated global exit.
  // Route 侧 appRules 先于自定义规则（终止规则），DNS 侧同序发射，避免同 matcher 冲突时 precedence 漂移。
  for (const rule of effectiveAppRules(config)) {
    if (!rule.enabled) continue;
    const preset = getAppPreset(rule.appId, config.customAppPresets);
    if (!preset) continue;
    const matchers = applicationProcessMatchers({
      processPaths: preset.processPaths,
      processPathRegex: preset.processPathRegex,
    });
    if (!matchers.length) continue;
    if (rule.action === 'direct') {
      // 直连去向：同用户域名规则，走 dns-lan 条件采纳三元组（split-horizon 修复，见 directExitDnsRules 注释）。
      for (const matcher of matchers) {
        dnsRules.push(...directExitDnsRules(matcher as Record<string, unknown>, false));
      }
      continue;
    }
    const server = `dns-app-${rule.appId}`;
    if (rule.action === 'proxy' && !dnsServers.some((s) => s.tag === server)) {
      dnsServers.push(
        enterpriseResolver(server, rule.targetServerId ?? config.selectedServerId) ??
          buildUserDns(server, foreign, `rule-sel-app-${rule.appId}`)
      );
    }
    for (const matcher of matchers) {
      dnsRules.push({
        ...matcher,
        ...(rule.action === 'block' ? { action: 'reject' } : { server }),
      });
    }
  }

  // 处理自定义规则中的 bypassFakeIP（仅 domain / domainSuffix / domainKeyword 三类域名规则有效）。
  // 可外化规则（smart/global + 已落盘 <base>.dns.json）→ 引用其 <base>-dns rule_set，值不进 DNS 配置
  // （改值原子替换文件 → fswatch 热重载、零重启）；inline / direct 模式 / 文件缺失降级 → 仍按值提取合并（现状）。
  // 用户路由仅 smart 生效（effectiveCustomRules）：global/direct 下 route 侧不 emit 自定义规则，其 bypassFakeIP DNS 也不应注入
  const dnsCustomRules = effectiveCustomRules(config);
  if (dnsCustomRules.length && enableFakeIp) {
    // #347：按**规则自身的去向**分桶，而非合并成一条恒 dns-bootstrap。bypassFakeIP 的语义是「不要假 IP、
    // 给我真实 IP」，而「真实 IP」是否可用取决于用谁解析：去向=代理的域名被境内递归解析（且这批域名恰恰
    // 是最容易被投毒的）→ 拿到 decoy 再送进隧道，正是本 issue 的同类错配。
    // proxy 桶按规则自身解析器分组（rule-sel-<id> / 企业 loopback），固定目标不再经全局 dns-remote。
    type BypassBucket = {
      domains: string[];
      suffixes: string[];
      keywords: string[];
      dnsTags: string[];
    };
    const mkBucket = (): BypassBucket => ({
      domains: [],
      suffixes: [],
      keywords: [],
      dnsTags: [],
    });
    const proxyBuckets = new Map<string, BypassBucket>();
    const proxyBucket = (server: string): BypassBucket => {
      let bucket = proxyBuckets.get(server);
      if (!bucket) {
        bucket = mkBucket();
        proxyBuckets.set(server, bucket);
      }
      return bucket;
    };
    const viaDirect = mkBucket();
    const externalize = proxyMode !== 'direct'; // direct 不外化（route 侧 generateCustomRules 不执行）；此处 dnsCustomRules 已 smart-only
    for (const rule of dnsCustomRules) {
      if (!rule.enabled || !rule.bypassFakeIP) continue;
      const isProxy = rule.action === 'proxy';
      if (externalize) {
        const plan = planCustomRule(rule);
        if (plan.kind !== 'inline' && plan.dnsRules) {
          const base = customRuleFileBase(rule.id);
          const dnsPath = path.join(getCustomRulesDir(), `${base}.dns.json`);
          if (require('fs').existsSync(dnsPath)) {
            const bucket = isProxy ? proxyBucket(ensureCustomRuleProxyDnsServer(rule)) : viaDirect;
            if (!bucket.dnsTags.includes(`${base}-dns`)) bucket.dnsTags.push(`${base}-dns`);
            continue; // 已外化：域名值走文件，不在此提取
          }
        }
      }
      // inline / direct / 文件缺失降级：取所有 domain/domainSuffix/domainKeyword 条件的值并集
      const domains: string[] = [];
      const suffixes: string[] = [];
      const keywords: string[] = [];
      for (const cond of ruleConditions(rule)) {
        const vals = (cond.values || []).map((v) => v.trim()).filter(Boolean);
        if (vals.length === 0) continue;
        if (cond.type === 'domain') {
          domains.push(...vals);
        } else if (cond.type === 'domainSuffix') {
          suffixes.push(...vals.map((d) => (d.startsWith('*.') ? d.slice(2) : d)));
        } else if (cond.type === 'domainKeyword') {
          keywords.push(...vals);
        }
      }
      if (!domains.length && !suffixes.length && !keywords.length) continue;
      const bucket = isProxy ? proxyBucket(ensureCustomRuleProxyDnsServer(rule)) : viaDirect;
      bucket.domains.push(...domains);
      bucket.suffixes.push(...suffixes);
      bucket.keywords.push(...keywords);
    }

    const bypassMatcher = (b: BypassBucket): Record<string, unknown> | null => {
      if (!b.domains.length && !b.suffixes.length && !b.keywords.length) return null;
      const matcher: Record<string, unknown> = {};
      if (b.domains.length) matcher.domain = b.domains;
      if (b.suffixes.length) matcher.domain_suffix = b.suffixes.flatMap(withDotPrefix);
      if (b.keywords.length) matcher.domain_keyword = b.keywords;
      return matcher;
    };
    // 桶空则一条都不出 —— 保证「没有该去向的 bypass 规则」时产物逐字节不变。
    const pushProxyBucket = (b: BypassBucket, server: string): void => {
      const matcher = bypassMatcher(b);
      if (matcher) {
        dnsRules.push({ ...matcher, server } as unknown as SingBoxDnsRule);
      }
      // 外化规则的域名匹配走 rule_set 引用（与上面 inline 合并规则相邻，OR 语义等价）
      if (b.dnsTags.length) {
        dnsRules.push({ rule_set: b.dnsTags, server } as unknown as SingBoxDnsRule);
      }
    };
    const pushDirectBucket = (b: BypassBucket): void => {
      const matcher = bypassMatcher(b);
      if (matcher) {
        // 直连去向沿用 dns-lan 条件采纳三元组（split-horizon 修复，见 directExitDnsRules 注释）。
        dnsRules.push(...directExitDnsRules(matcher, false));
      }
      if (b.dnsTags.length) {
        dnsRules.push(...directExitDnsRules({ rule_set: b.dnsTags }, false));
      }
    };
    // 同一域名被两向同时 bypass 时代理桶先命中（DNS 规则首命中即停）：宁可拿到境外可用的解析结果。
    for (const [server, bucket] of proxyBuckets) pushProxyBucket(bucket, server);
    pushDirectBucket(viaDirect);
  }

  // #347 出口影子规则：为「去向=直连」的用户自定义规则 / 应用分流补回境内解析器。
  //
  // 为什么需要：route 侧 `action:'resolve'` 一开，目的域名的解析就从「direct 出站自己的 domain_resolver
  // （getDomesticResolverTag，境内、无 detour）」被抢占成「走 dns.rules 首命中」，而 dns.rules 的兜底腿是
  // dns-remote（detour=proxy-selector=隧道）。于是「被用户强制直连的域名」变成 出口=直连、解析器=隧道 ——
  // 正是本 issue 的镜像错配，且让本该直连的流量反过来依赖隧道可用性；内网/私网域名经隧道解必 NXDOMAIN，
  // 而 resolve 失败在 route/route.go:663-667 是 fatalErr、**无「退回发域名」兜底** → 连接直接被杀。
  // 位置不变量写在 singbox-route-builder 的 resolve 发射点（第三条）。
  //
  // 发射条件三条：
  //   · **两个 FakeIP 分支都发**。FakeIP 开：核内部 lookup（allowFakeIP=false）跳过 fakeip server 继续往下
  //     匹配，落 S0/S1 的 geo 二分。FakeIP 关：根本没有 fakeip 那条，兜底腿（smart 正向=dns-remote）同样把它
  //     吸走。后者是撤掉 usesFakeIp 前置门（见 custom-rule-files#resolvesDestinationAhead）后**新可达**的格子
  //     —— 经 mixed-in 入站（无条件发射）进来的流量目的地恒为域名，与 FakeIP 无关，故必须同样补。
  //   · **只镜像直连向**。去向=代理的规则落兜底腿已经是隧道解析（除非该域名同时在 region-local geo 内，
  //     那属既有的少数派错配，不在本 PR 射程）。
  //   · **不必再判 smart**。global 是真·全局、忽略用户分流，而该门控已在单一真值点上：effectiveCustomRules /
  //     effectiveAppRules 对非-smart 一律返空（singbox-config-helpers），本函数于是自然空转。在此重复判一次
  //     是死条件（变异实测不红），反而制造「有两处门」的假象。route 侧没有 direct 去向时 DNS 侧不得单方面
  //     拐向境内 —— 该跨模块契约由 INV-EXIT-7 钉住。
  // toggle 关 ⇒ 一条都不发 ⇒ 逐字节回到历史形态，回退路径干净。
  const pushDirectExitShadowRules = (): void => {
    const directDomains: string[] = [];
    const directSuffixes: string[] = [];
    const directKeywords: string[] = [];
    for (const rule of dnsCustomRules) {
      if (!rule.enabled || rule.action !== 'direct') continue;
      // 投影已完整发射过的规则不再重复发影子（同 matcher 同 server，死规则）。
      if (projectedRuleIds.has(rule.id)) continue;
      // 恒取 inline 值（不复用外化的 <base>-dns rule_set：那批 tag 只为 bypassFakeIP 注册，语义不同）。
      for (const cond of ruleConditions(rule)) {
        const vals = (cond.values || []).map((v) => v.trim()).filter(Boolean);
        if (vals.length === 0) continue;
        if (cond.type === 'domain') {
          directDomains.push(...vals);
        } else if (cond.type === 'domainSuffix') {
          directSuffixes.push(...vals.map((d) => (d.startsWith('*.') ? d.slice(2) : d)));
        } else if (cond.type === 'domainKeyword') {
          directKeywords.push(...vals);
        }
      }
    }
    if (directDomains.length || directSuffixes.length || directKeywords.length) {
      const matcher: Record<string, unknown> = {};
      if (directDomains.length) matcher.domain = directDomains;
      if (directSuffixes.length) matcher.domain_suffix = directSuffixes.flatMap(withDotPrefix);
      if (directKeywords.length) matcher.domain_keyword = directKeywords;
      dnsRules.push(...directExitDnsRules(matcher, true));
    }
  };

  // Unified domain/application rules share their displayed order for DNS as well as routing.
  // Keep infrastructure DNS rules above; process identity never becomes a domain-only match.
  // 用户自定义规则的 DNS 侧投影。FakeIP 开启时拆两截发射：
  //   · block 规则留在 fakeip catch-all 之前（DNS 层 reject 语义不变）；
  //   · direct/proxy 规则移到 fakeip catch-all 之后（见下方 FakeIP 分支发射点）并加 query_type A/AAAA——
  //     客户端 A/AAAA 查询必须命中 fakeip 拿假 IP、保留域名上下文，route 侧才能按域名命中用户规则。
  //     若投影挡在 catch-all 之前，客户端拿到真实 IP，而 SSH 等无 SNI 协议的连接无域名可反查（FakeIP 开启时
  //     reverse_mapping 关闭），route 侧域名规则永远匹配不上、落兜底走错出口（P8：github 域名直连规则下
  //     ssh 卡死即此根因）。真实解析只留给内核 dial-time lookup（allowFakeIP=false 跳过 fakeip server 继续
  //     匹配），解析器按规则去向分桶（direct→境内、proxy→随规则 selector），与 #347 出口影子规则同语义。
  //   · 非 FakeIP 路径（系统代理等）无 catch-all，维持原位全量发射：客户端拿按去向解析的真实 IP 正是正确语义。
  // 顺序不变量：用户规则在 route 侧是终止规则且排在 geo 之前，DNS 侧首命中即停，投影必须先于出口影子/geo 二分。
  // 只要存在启用的自定义规则就投影（不依赖 app/process 规则是否存在）；企业目标的 proxy 规则走节点专属解析器。
  const hasEnabledCustomRules = dnsCustomRules.some((rule) => rule.enabled);
  // 已被投影完整发射的规则 id：direct 规则经投影后，#347 出口影子规则对其是逐字段重复
  // （同 matcher + 同 server = getDomesticResolverTag），再发一条恒为死规则 → 影子收集时跳过。
  // 混合条件（含 port 等非域名条件）的规则投影会整体跳过，影子照旧收集其域名部分，不受影响。
  const projectedRuleIds = new Set<string>();
  const userRuleDnsQueryTypes = new Set([
    'domain',
    'domainSuffix',
    'domainKeyword',
    'domainRegex',
    'processName',
    'processPath',
    'processPathRegex',
  ]);
  const emitCustomRuleDnsRules = (
    part: 'block' | 'routed' | 'all',
    withQueryType: boolean
  ): void => {
    for (const rule of dnsCustomRules) {
      if (!rule.enabled) continue;
      if (
        part !== 'all' &&
        (part === 'block' ? rule.action !== 'block' : rule.action === 'block')
      ) {
        continue;
      }
      const conditions = ruleConditions(rule);
      if (conditions.some((condition) => !userRuleDnsQueryTypes.has(condition.type))) continue;
      const matchers = conditions.map(condMatcherFields);
      if (!matchers.length || matchers.some((matcher) => !matcher)) continue;
      const matcher =
        matchers.length === 1
          ? matchers[0]!
          : { type: 'logical', mode: rule.combineMode ?? 'or', rules: matchers };
      if (rule.action === 'block') {
        dnsRules.push({ ...matcher, action: 'reject' } as unknown as SingBoxDnsRule);
        continue;
      }
      if (rule.action === 'direct') {
        // 直连去向：有 LAN 解析器时发「dns-lan 条件采纳 + 境内兜底」三元组（split-horizon 修复，见
        // directExitDnsRules 注释）；否则单条境内解析器（历史形态，字节不变）。
        dnsRules.push(...directExitDnsRules(matcher as Record<string, unknown>, withQueryType));
        projectedRuleIds.add(rule.id);
        continue;
      }
      const server = ensureCustomRuleProxyDnsServer(rule);
      dnsRules.push({
        ...matcher,
        ...(withQueryType ? { query_type: ['A', 'AAAA'] } : {}),
        server,
      } as unknown as SingBoxDnsRule);
      projectedRuleIds.add(rule.id);
    }
  };
  if (hasEnabledCustomRules) {
    emitCustomRuleDnsRules(enableFakeIp ? 'block' : 'all', false);
  }

  // 智能分流/全局代理模式下的 DNS 规则
  if (proxyMode === 'smart' || proxyMode === 'global') {
    if (enableFakeIp) {
      // Clash-style 全局 FakeIP：全部 A/AAAA 解析走 FakeIP 返回 198.18 伪装 IP；浏览器连接时 sing-box 按伪装 IP
      // 查缓存还原域名交给 Route 引擎——命中 geosite-cn 走 direct（此时才真正发起本地 DNS 查询拿真实 IP），
      // 否则落入 proxy，域名随包完整发给代理节点。
      dnsRules.push({
        query_type: ['A', 'AAAA'],
        server: 'fakeip',
        // #347：压 fakeip 反查错配的暴露窗口。fakeip 映射本身无 TTL、永不过期，只在地址池回卷时被覆盖；
        // 真实错配窗口 =「某假 IP 被回卷复用给新域名」∩「客户端仍持有旧域名的该假 IP 缓存」，本值只压后半个
        // 条件：600s（C.DefaultDNSTTL）→ 60s。写成「消除错配」不成立，写成「把窗口压小一个数量级」才准确。
        //
        // **取值 60 的由来（原为 5，随内核升级下调保护强度）**：前半个条件的根因已由上游
        // SagerNet/sing-box#4406 修复（计数器落盘只写本进程首次分配位置 → 改为定时器读受 mutex 保护的最新值），
        // 随包核 1.14.0-beta.14 起包含。修复后非优雅退出最多丢一个 FakeIPMetadataSaveInterval(10s) 的进度，
        // 地址回卷从「每次重启必然重洗低位」降为「硬杀前 10 秒内分配的地址」，碰撞已属罕见。
        // 代价侧实测（Windows，20 个活跃域名，getaddrinfo 路径）：TTL=5 → 242 次查询/分钟、sing-box CPU
        // 93.8ms/min（≈0.16% 单核）；TTL=60 → 约 1/12。Windows DNS Client 严格遵守本 TTL（缓存条目实测
        // 按秒递减），故倍率是真实的。为一个已修复的缺陷长期给所有用户 12 倍查询放大不划算，60 保留一个
        // 数量级的兜底、代价降一档。下界仍由「别把客户端解析器打成忙等」约束，两侧留余量。
        rewrite_ttl: FAKEIP_REWRITE_TTL,
      } as SingBoxDnsRule);
      // P8 修复：用户 direct/proxy 规则的 DNS 投影。必须在 fakeip catch-all 之后——客户端查询命中 fakeip 即停
      // 拿假 IP（域名上下文保留，route 侧按域名命中用户规则，SSH 等无 SNI 协议也生效）；内核 dial-time lookup
      // （allowFakeIP=false）跳过 fakeip 继续匹配到这里，按规则去向拿真实 IP。先于出口影子规则/geo 二分
      // （用户去向优先）。query_type A/AAAA 防止 HTTPS(TYPE65) 等非地址查询被拐去真实解析、与 A 记录的假 IP 不一致。
      if (hasEnabledCustomRules) emitCustomRuleDnsRules('routed', true);
      // 位置：fakeip catch-all 之后（app 侧查询命中 fakeip 即停、走不到这里）、S0/S1 之前（用户去向优先于 geo 二分）。
      if (resolveAhead) pushDirectExitShadowRules();
      pushAutomaticCountryDns();
      // R1（§14.4，P6/P7 ROOT）：FakeIP 分支补回境内/境外分类的「影子规则」。上游语义：app 侧查询 Exchange 命中
      // fakeip 即停（到不了下面这些规则 → 字节不变）；endpoint（WARP/WG/TS，必须本机解析目的域名 IP 才能灌进隧道）
      // dial 的 Lookup 跳过 fakeip 继续走这些规则 → **天然只作用于 dial-time 目的解析**。修根因：endpoint 目的域名原
      // 落 dns.final=dns-domestic（境内递归被 GFW 分钟级间歇投毒 → decoy IP → 隧道打向 Facebook → Meta 证书；P7 gstatic
      // geo 错位）。镜像非 FakeIP 分支（下方 else）的 region/localGeo/reverse 单一真值。
      // 派生量（region/localGeo/localResolver/fallthroughResolver）已上提到 fake-ip-filter 块之前，此处只消费。
      // S0 境内内容（geosite-cn 等）→ 境内解析器（零延迟，与 route 侧 geosite-cn→direct 对齐）。
      // #347 加门控 fakeipSplitActive：**必须与 route 侧 geo 块同门控**。global / smart+region 关时 route 侧
      // 没有 geosite-cn→direct、出口恒是代理，此时再把 geosite-cn 交给境内解析器 = 境内视角地址送进隧道。
      if (fakeipSplitActive && fakeipLocalGeo.length > 0) {
        dnsRules.push({
          query_type: ['A', 'AAAA'],
          rule_set: fakeipLocalGeo.length === 1 ? fakeipLocalGeo[0] : fakeipLocalGeo,
          server: fakeipLocalResolver,
        } as SingBoxDnsRule);
      }
      // S1 境外（A/AAAA catch-all）→ dns-remote（dns.google，detour=proxy-selector，经当前出口隧道解析）= native-WARP
      // 等价：恒干净（GFW/境内审查触不到）+ geo 最优（解析视角=出口位置）。治 endpoint 目的域名 dial 解析被投毒（P6/P7）。
      // 注：§14.4 原设计的 ip_accept_any「error-fallthrough」经 sing-box check（1.14.0-alpha.43）**证伪**——ip_accept_any
      // 是 Response Match Field（需 match_response + 前置 evaluate action），用于**过滤响应**非**错误回退**，且平凡 server
      // 规则已通过 check。故改平凡 catch-all、去 S2（S1 catch-all 后 S2 不可达）。退化语义：China-exit / 隧道未热时
      // dns-remote 失败 → SERVFAIL（该场景今天经 dns-domestic 拿真 IP 但 China exit 也连不上，不劣化；R25 等价）。
      dnsRules.push({
        query_type: ['A', 'AAAA'],
        server: fakeipFallthroughResolver,
      } as SingBoxDnsRule);
    } else {
      // 未开 FakeIP（如系统代理模式）：用 geosite 规则各自解析正确 IP（但容易被墙污染）
      if (proxyMode === 'smart') {
        // 地区分流的 DNS 解析器划分，镜像 route 侧 localOut/foreignOut/final 的 reverse 翻转（单一真值同源）：
        //   geo tag 复用 region-routing（与 route 侧 REGION_LOCAL_GEO 同源）：cn=['geosite-cn']（逐字节=今日）/
        //     ir=['geosite-category-ir'] / ru=['geosite-category-ru']。
        //   · 正向（reverse=false）：region-local（国内）域名→dns-domestic（国内直连解析最优 IP）、其余 fallthrough
        //     →dns-remote、final=dns-domestic（=今日行为，逐字节不变）。
        //   · 反向（reverse=true，如「回国」）：region-local（国内）域名→dns-remote（经回国节点解析国内最优 IP，
        //     避免境外直接解国内域名拿到不可达/慢的 IP）、其余→dns-domestic、final 同步翻为 dns-remote。
        //   与 route 侧 localOut=reverse?proxy:direct / foreignOut=reverse?direct:proxy / final 翻转一一对应。
        const region = effectiveRegionRouting(config);
        // #7 fail-closed：引用 region geo rule_set 前镜像 route 侧「本地 .srs 缺失即跳过」——DNS 侧无末尾悬空剪枝，
        //   悬空 rule_set 会令 sing-box `initialize rule-set` FATAL。geosite-cn 随包恒在、ir/ru 的 .srs 亦随包
        //   （resources/data），缺失（损坏/未 seed）时跳过该 region-local 规则：所有域名 fallthrough 到 final，
        //   次优但不崩（route 侧同款 fail-closed，重下资源后自动恢复）。
        const runtimeDir = getRuntimeRulesDir();
        const localGeo = localRegionGeo(region).geosite.filter((tag) => {
          const fileName = findBuiltin(tag)?.fileName ?? `${tag}.srs`;
          return isValidSrsFile(path.join(runtimeDir, fileName));
        });
        // region-local 与其余侧各自的解析器（reverse 翻转）。
        // 根治 §3.2：正向（默认 CN）region-local（geosite-cn 国内内容）解析改走 getDomesticResolverTag（race on→共用
        // dns-node-race 多上游 / off→dns-domestic）。reverse（回国）不动（国内域名经回国节点 dns-remote，逻辑特殊）。
        const localResolver = region.reverse
          ? 'dns-remote'
          : getDomesticResolverTag(config, 'dns-domestic');
        const fallthroughResolver = region.reverse ? 'dns-domestic' : 'dns-remote';
        // #347 出口影子规则（与 FakeIP 分支同源，理由见 pushDirectExitShadowRules）。位置：geo 二分与兜底腿
        // **之前** —— 用户规则在 route 侧是终止规则且排在 geo 之前，DNS 侧首命中即停，顺序必须一致。
        // 本分支无 fakeip catch-all，故这批规则同时作用于客户端自身查询：对「被强制直连」的域名而言，
        // 用本机视角解析正是正确语义（与 route 侧去向一致），不是副作用。
        if (resolveAhead) pushDirectExitShadowRules();
        pushAutomaticCountryDns();
        if (localGeo.length > 0) {
          dnsRules.push({
            // 单 tag 与历史一致序列化为标量字符串（保 cn 逐字节）；多 tag 走数组。
            rule_set: localGeo.length === 1 ? localGeo[0] : localGeo,
            server: localResolver,
          } as SingBoxDnsRule);
        }

        // 此处移除了 rule_set: 'geosite-geolocation-!cn'，因为 1.12 的 singbox 在
        // dns block 里跑规则集会导致某些内置不支持的匹配失效或报错，一律 fallthrough（正向 dns-remote / 反向 dns-domestic）
        dnsRules.push({
          server: fallthroughResolver,
        } as SingBoxDnsRule);

        // final 兜底解析器同步翻转：反向时未命中任何规则的查询应走 dns-remote（回国节点）。仅 smart 非-FakeIP +
        //   region.enabled + reverse 才翻（正向/关地区分流/FakeIP 路径 final 保持 dns-domestic 逐字节不变）。
        if (region.enabled && region.reverse) {
          dnsConfig.final = 'dns-remote';
        }
      } else {
        dnsRules.push({
          query_type: ['A', 'AAAA'],
          server: 'dns-remote',
        } as SingBoxDnsRule);
      }
    }
  }

  // P4b ⭐tailnet 按名解析：注入 tailscale DNS server + preferred_by 规则。preferred_by 让 tailnet search domain /
  // MagicDNS 短名自动归位到此节点解析——替代硬编码后缀。与 doh.pub/google **并存**：仅 preferred_by 命中的 tailnet 名走
  // dns-tailscale，其余域名规则/final 不变（preferred_by 规则置于尾部 catch-all 之前，不影响既有分流字节）。
  // accept_search_domain 与 preferred_by 强联动：故二者同开同关（resolveByName 一个开关同时拉起 server + 规则）。
  // 根治 §3.5：gate 放宽到「resolveByName 开 + 该 TS endpoint 已发射（pendingEndpoints）」——**不再绑 selectedServerId===
  // 此TS（主出口）**。TS 仅组网/子网路由、用别的节点出网时，MagicDNS 短名访问 tailnet 设备照常生效；preferred_by 只命中
  // tailnet 名，非主出口注入不干扰主出口 DNS。优先选中的 TS（若它 resolveByName 开且发射），否则第一个候选。
  const tsResolveNode = (() => {
    const emittedTags = new Set(pendingEndpoints.map((e) => e.tag));
    const candidates = config.servers.filter(
      (s) =>
        s.protocol.toLowerCase() === 'tailscale' &&
        s.tailscaleSettings?.resolveByName &&
        emittedTags.has(idToTagMap.get(s.id) ?? '')
    );
    if (candidates.length === 0) return null;
    return candidates.find((s) => s.id === config.selectedServerId) ?? candidates[0];
  })();
  if (tsResolveNode) {
    const epTag = idToTagMap.get(tsResolveNode.id) ?? null;
    if (epTag) {
      dnsServers.push({
        tag: TS_NAME_DNS_TAG,
        type: 'tailscale',
        // tailscale DNS server 必填：引用该 mesh 节点的 endpoint tag（缺失则 sing-box FATAL）。
        endpoint: epTag,
        accept_search_domain: true,
        ...(tsResolveNode.tailscaleSettings?.acceptDefaultResolvers
          ? { accept_default_resolvers: true }
          : {}),
      });
      // preferred_by 规则须置于「全量 catch-all（smart/global 的 fallthrough / FakeIP query_type 全匹配）」**之前**，
      // 否则无条件 catch-all 先短路、preferred_by 永不命中。故 unshift 到规则链最前（tailnet 名为具体名优先归位，
      // 高优先合理；非 tailnet 名不被 preferred_by 命中，照常 fallthrough 既有规则，字节不变）。
      dnsRules.unshift({
        preferred_by: [TS_NAME_DNS_TAG],
        action: 'route',
        server: TS_NAME_DNS_TAG,
      } as SingBoxDnsRule);
      log('info', `Tailscale 按名解析已启用：tailnet 名 → ${TS_NAME_DNS_TAG}(endpoint=${epTag})`);
    } else {
      log('warn', 'Tailscale 按名解析已开启，但未能定位选中节点的 endpoint tag，已跳过');
    }
  }

  // §15 主核测速探测池 DNS 规则（§15.11-F3 修：unshift 到 dns.rules **绝对最前**——先于 preferred_by/tailscale/
  //   节点域名/bootstrap/captive/NTP/fakeip 等一切规则）：inbound 键控（probe-in-k），仅匹配探测流量、对其取绝对优先，
  //   故对 app 流量逐字节 no-op（无 app 入站为 probe-in-k）。防病态自配测速目标（captive/含 ntp/stun 域名）被 inbound
  //   无关的 fakeip-filter 规则先命中→WG/WARP 走错解析器 geo 错位。端点（WG/WARP）经 probe-in-k 测速时目标域名 dial
  //   解析继承该入站上下文 → dns-probe-exit-k（穿被测节点隧道，AliDNS ECS 按出口 geo 返 IP，镜像临时核 dns-exit）。
  //   disable_cache 必需（槽跨节点轮换，缓存 geo 答案污染下一节点）。proxy 协议目标域名 ATYP=domain 透传出口远端解析
  //   （不碰本机 DNS），此规则对其为 no-op → 透传不变量保持。仅池就绪时注入；空=零注入（各模式路径逐字节不变）。
  if (probePoolPorts.length > 0) {
    const probeRules: SingBoxDnsRule[] = [];
    for (let k = 0; k < probePoolPorts.length; k++) {
      probeRules.push({
        inbound: [`probe-in-${k}`],
        query_type: ['A', 'AAAA'],
        action: 'route',
        server: `dns-probe-exit-${k}`,
        disable_cache: true,
      } as SingBoxDnsRule);
    }
    dnsRules.unshift(...probeRules);
  }

  // V37 出口伴测 / 出口 IP 探测 inbound 键控 DNS 规则（unshift 到最前，仅匹配 probe-proxy-in 探测流量、对 app 逐字节 no-op）。
  // 探测目标恒被 route 钉死走当前出口（route-builder probe-proxy-in → proxy-selector），故其 dial 解析必须「以出口视角」
  // （geo 正确）且 transport 须任意隧道栈（WG/WARP gVisor · tsnet gVisor · proxy）皆可承载。
  // → 指专用 dns-probe-exit-proxy（223.5.5.5 DoH:443，detour=proxy-selector，见上方 server 定义 §17.5）：China-reachable
  // 治大陆出口 + TCP/DoH 穿 tsnet 治 TS-exit。同时绕过 S0/S1 地区分类（把探测当独立路径，避免 www.gstatic.com 落 geosite-cn
  // → dns-domestic → 隧道拨 CN geo IP 失败=V37 原病）。取代历史两半解：§17.1 udp-223.5.5.5(死 TS) 与 §17.4 dns-remote(死大陆)。
  // disable_cache：proxy-selector 随热切换跨节点，缓存 geo 答案污染下一节点。仅 probe-proxy-in 就绪时注入。
  if (probeProxyPort) {
    dnsRules.unshift({
      inbound: ['probe-proxy-in'],
      query_type: ['A', 'AAAA'],
      action: 'route',
      server: 'dns-probe-exit-proxy',
      disable_cache: true,
    } as SingBoxDnsRule);
  }

  dnsConfig.rules = dnsRules;
  return dnsConfig;
}
