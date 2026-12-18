/**
 * 安卓配置**真机内核启动门** —— 把 buildAndroidCoreConfig 的产物交随包 sing-box **真正运行**，
 * 而不是只做 `sing-box check`。
 *
 * 为什么 check 不够（实证，issue「安卓连接失败：start dns/https[dns-direct]: detour to an empty direct
 * outbound makes no sense」）：同一配置 `sing-box check` exit=0、`sing-box run` 立即 FATAL——DNS
 * transport 的构造校验只在服务启动期执行，check 阶段无牙。只靠 check 门就意味着这类错误必然漏到
 * 真机、靠用户报错逐个回填，本门即为此类「运行期才炸」的配置错误建终结拦截。
 *
 * 覆盖矩阵：proxyMode global / direct / smart × 选中节点（含 detour 前置链）× 自定义规则动作
 * （proxy/direct/block）。每个配置都要求内核**完成启动（日志出现 sing-box started）且无 FATAL**。
 *
 * 能力边界（如实）：tun 入站在测试机（无 root/无 utun 授权）建不起来，故把 tun 入站换成同 listen 语义的
 * mixed 入站后再启动——DNS/出站/endpoint/路由/服务等**全部启动期构造路径**原样保留并被真实执行；
 * tun 设备创建本身（纯平台层、与配置生成无关）不在本门覆盖内。smart 模式的 rule_set 用 source 格式
 * 临时文件提供真实规则集，不剪裁、不跳过。
 *
 * 门的有牙证明：最后一个用例是变异自检——把 dns-direct 重新加回 `detour:'direct'`（即本次事故的
 * 原始错误形态），要求启动必须 FATAL；若该用例变绿说明 harness 恒真、门已失效。
 *
 * 调用位置与 singbox-check-gate 一致：需随包内核，排除出默认 `npm test`，由 `npm run test:core-gate`
 * 跑；核缺失即硬 fail、无任何豁免开关。
 */
import * as os from 'os';
import * as fs from 'fs';
import * as path from 'path';
import { spawn } from 'child_process';
import { buildAndroidCoreConfig } from '../android-core-config';
import { createDefaultConfig } from '../config-defaults';
import type { ServerConfig, UserConfig } from '../types';
import type { SingBoxConfig } from '../../main/services/singbox-config-types';

const REPO_ROOT = path.resolve(__dirname, '../../..');
function bundledCorePath(): string {
  if (process.platform === 'win32') return path.join(REPO_ROOT, 'resources/win/sing-box.exe');
  if (process.platform === 'darwin') {
    return path.join(
      REPO_ROOT,
      process.arch === 'arm64' ? 'resources/mac-arm64/sing-box' : 'resources/mac-x64/sing-box'
    );
  }
  return path.join(REPO_ROOT, 'resources/linux/sing-box');
}
const CORE = bundledCorePath();

function node(overrides: Partial<ServerConfig> = {}): ServerConfig {
  return {
    id: 'node-a',
    name: 'Test',
    protocol: 'vless',
    address: 'example.com',
    port: 443,
    uuid: '00000000-0000-4000-8000-000000000001',
    network: 'ws',
    security: 'tls',
    wsSettings: { path: '/ws', headers: { Host: 'example.com' } },
    tlsSettings: { serverName: 'example.com' },
    ...overrides,
  } as ServerConfig;
}

function config(): UserConfig {
  const value = createDefaultConfig('test-secret');
  const chain = { ...structuredClone(node()), id: 'node-chain', address: 'chain.example.com' };
  value.servers = [node(), chain];
  value.selectedServerId = node().id;
  value.customRules = [
    { id: 'r1', type: 'domain', values: ['proxy.example.com'], action: 'proxy', enabled: true },
    { id: 'r2', type: 'domain', values: ['direct.example.com'], action: 'direct', enabled: true },
    { id: 'r3', type: 'domain', values: ['block.example.com'], action: 'block', enabled: true },
  ] as never;
  return value;
}

/** source 格式 rule_set（json），覆盖 smart 分流引用本地规则集的真实构造路径。 */
function writeSourceRuleSet(dir: string): { tag: string; path: string; format: 'source' } {
  const file = path.join(dir, 'region.srs.json');
  fs.writeFileSync(
    file,
    JSON.stringify({ version: 3, rules: [{ domain_suffix: ['cn.example.com'] }] })
  );
  return { tag: 'region-cn', path: file, format: 'source' };
}

type MutableConfig = Record<string, unknown>;

/**
 * tun 入站无法在测试机创建（需 root/utun 授权），换成 mixed 入站保留其余全部启动期构造路径；
 * api/mixed 监听端口换成高位随机段避免并行用例冲突。
 * 启动完成的判据是内核自身日志事件（`sing-box started`），不是固定时长猜测——内核启动失败
 * 会先 exit/FATAL，启动成功会打出该行；仅有「既不退出也不 started」的异常挂起才落到兜底超时。
 */
async function bootKernel(cfg: SingBoxConfig | MutableConfig, tag: string): Promise<string> {
  const dir = fs.mkdtempSync(path.join(os.tmpdir(), 'sb-boot-'));
  const portBase = 24000 + Math.floor(Math.random() * 20000);
  const cloned = structuredClone(cfg) as {
    inbounds?: Record<string, unknown>[];
    services?: Record<string, unknown>[];
  };
  let mixedPortOffset = 0;
  cloned.inbounds = (cloned.inbounds ?? []).map((inbound) => {
    if (inbound.type === 'tun') {
      return { type: 'mixed', tag: inbound.tag, listen: '127.0.0.1', listen_port: portBase };
    }
    // 生成配置本身还带一个 mixed 入站（固定 7890）；测试机可能已有代理占用该端口，
    // 同样替换为随机高位端口，保留入站构造路径且避免环境冲突。
    if (inbound.type === 'mixed') {
      return { ...inbound, listen: '127.0.0.1', listen_port: portBase + 2 + mixedPortOffset++ };
    }
    return inbound;
  });
  for (const service of cloned.services ?? []) {
    if (service.type === 'api') service.listen_port = portBase + 1;
  }
  const file = path.join(dir, 'config.json');
  fs.writeFileSync(file, JSON.stringify(cloned));
  const child = spawn(CORE, ['run', '-c', file], { stdio: ['ignore', 'pipe', 'pipe'] });
  let output = '';
  child.stdout.on('data', (d) => (output += d));
  child.stderr.on('data', (d) => (output += d));
  // tsconfig lib 为 es2022（Promise.withResolvers 类型未定），用等价的最小 deferred；
  // executor 仅作同步捕获 resolve 之用，控制流仍是线性的。
  let resolve!: (v: 'exited' | 'started' | 'stalled') => void;
  const promise = new Promise<'exited' | 'started' | 'stalled'>((r) => {
    resolve = r;
  });
  child.on('exit', () => resolve('exited'));
  // 集成测试不得不使用真实时钟：被测对象是真实子进程，fake timers 驱动不了它的启动进度。
  // 但这不是固定时长猜测——正常路径在 `sing-box started` 日志事件到达时即刻返回，超时只是挂起兜底。
  const stallTimer = setTimeout(() => resolve('stalled'), 8000);
  const poll = setInterval(() => {
    if (output.includes('sing-box started')) resolve('started');
  }, 20);
  const verdict = await promise;
  clearTimeout(stallTimer);
  clearInterval(poll);
  if (child.exitCode === null && !child.killed) child.kill('SIGKILL');
  const fatal = /FATAL|panic:/.test(output);
  if (verdict !== 'started' || fatal) {
    throw new Error(`[${tag}] 内核启动失败（${verdict}）:\n${output.trim().slice(0, 2000)}`);
  }
  return output;
}

describe('安卓配置内核启动门（真跑 sing-box，非 check）', () => {
  it('随包内核必须存在', () => {
    fs.accessSync(CORE, fs.constants.X_OK);
  });

  it.each(['global', 'direct', 'smart'] as const)(
    'proxyMode=%s 生成配置真实启动存活',
    async (mode) => {
      const dir = fs.mkdtempSync(path.join(os.tmpdir(), 'sb-boot-cfg-'));
      const value = config();
      value.proxyMode = mode;
      const generated = buildAndroidCoreConfig(value, {
        stateDirectory: '/data/user/0/com.dsanying.shadowvpn.app/files/core',
        localRegionRuleSet: writeSourceRuleSet(dir),
      });
      // 防「碰巧不含被验形态」的假绿：smart 必须真的带 rule_set；global 必须真的走 proxy-selector。
      if (mode === 'smart') expect(generated.route?.rule_set?.length).toBeGreaterThan(0);
      if (mode === 'global') expect(generated.route?.final).toBe('proxy-selector');
      await bootKernel(generated, `mode-${mode}`);
    }
  );

  it('选中节点带 detour 前置链的配置真实启动存活', async () => {
    const value = config();
    value.servers[0] = { ...value.servers[0], detour: 'node-chain' };
    const generated = buildAndroidCoreConfig(value, {
      stateDirectory: '/data/user/0/com.dsanying.shadowvpn.app/files/core',
    });
    const hasChainDetour = generated.outbounds?.some(
      (o) => 'detour' in o && o.detour === 'node-node-chain'
    );
    expect(hasChainDetour).toBe(true);
    await bootKernel(generated, 'detour-chain');
  });

  // 协议矩阵：用户真机节点协议不可预知，任何协议的出站构造错误都必须在本门拦截，
  // 而不是等用户上报。每种协议一个最小有效节点，全局模式真实启动内核。
  it.each([
    ['trojan', { protocol: 'trojan', password: 'pw', network: 'tcp', security: 'tls' }],
    ['hysteria2', { protocol: 'hysteria2', password: 'pw', security: 'tls', port: 443 }],
    [
      'shadowsocks',
      {
        protocol: 'shadowsocks',
        network: 'tcp',
        security: 'none',
        shadowsocksSettings: { method: 'aes-128-gcm', password: 'pw' },
      },
    ],
    [
      'vmess',
      {
        protocol: 'vmess',
        uuid: '00000000-0000-4000-8000-000000000001',
        network: 'tcp',
        security: 'none',
      },
    ],
    [
      'tuic',
      {
        protocol: 'tuic',
        uuid: '00000000-0000-4000-8000-000000000001',
        password: 'pw',
        security: 'tls',
      },
    ],
  ] as const)('协议 %s 节点配置真实启动存活', async (protocol, overrides) => {
    const value = config();
    value.servers = [
      {
        ...node(),
        id: `node-${protocol}`,
        network: undefined,
        wsSettings: undefined,
        tlsSettings: overrides.security === 'tls' ? { serverName: 'example.com' } : undefined,
        ...overrides,
      } as ServerConfig,
    ];
    value.selectedServerId = `node-${protocol}`;
    const generated = buildAndroidCoreConfig(value, {
      stateDirectory: '/data/user/0/com.dsanying.shadowvpn.app/files/core',
    });
    // 防假绿：该协议出站必须真实存在于产物中。
    expect(generated.outbounds?.some((o) => o.type === protocol)).toBe(true);
    await bootKernel(generated, `proto-${protocol}`);
  });

  it('变异自检：dns-direct 加回 detour=direct 必须启动 FATAL（证明门抓得到本次事故形态）', async () => {
    const value = config();
    const generated = buildAndroidCoreConfig(value, {
      stateDirectory: '/data/user/0/com.dsanying.shadowvpn.app/files/core',
    });
    const dnsServers = generated.dns?.servers ?? [];
    const dnsDirect = dnsServers.find((s) => s.tag === 'dns-direct');
    expect(dnsDirect && 'detour' in dnsDirect ? dnsDirect.detour : undefined).toBeUndefined();
    // 变异：恢复事故形态（经 JSON 往返抹掉类型，模拟内核视角的纯数据）。
    const mutated = JSON.parse(JSON.stringify(generated)) as {
      dns: { servers: Record<string, unknown>[] };
    };
    const target = mutated.dns.servers.find((s) => s.tag === 'dns-direct');
    if (!target) throw new Error('变异目标缺失：配置里必须有 dns-direct');
    target.detour = 'direct';
    await expect(bootKernel(mutated, 'mutation')).rejects.toThrow(/empty direct outbound|FATAL/);
  });
});
