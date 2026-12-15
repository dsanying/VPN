/** SWC 编译测试；TypeScript 7 类型检查由 test:types 单独执行。 */
module.exports = {
  testEnvironment: 'node',
  // 全量并行测试时，真实子进程/本地 socket/文件归档类用例会被调度延迟；默认 5s 会产生
  // 与断言无关的假失败（曾命中 engine-lifecycle / operation-context / official-wire / warm-ttfb）。
  // 统一放宽到 30s：不放宽任何断言，只给慢环境留出执行时间。
  testTimeout: 30_000,
  roots: [
    '<rootDir>/src',
    '<rootDir>/web/src/store',
    '<rootDir>/web/src/hooks/__tests__',
    '<rootDir>/web/src/mobile/__tests__',
    '<rootDir>/web/src/pages/NodesPage/__tests__',
    '<rootDir>/web/src/domain',
  ],
  testMatch: ['**/__tests__/**/*.test.ts', '**/?(*.)+(spec|test).ts'],
  // `sing-box check` 门需要**随包内核**（resources/<平台>/sing-box，66–74MB、已 gitignore），默认 `npm test` 与 CI
  // 测试 job 都没有它。故把该门移出默认测试集，改由 `npm run test:core-gate` 单独跑——该 script 已接进
  // package:* / dist:* 链（这些链先跑 fetch:core，核在那里恒存在），有真实执行位置而非只写在文档里。
  // 门本身「核缺失即硬 fail、绝不静默 skip」的语义不变：它只在核确定存在的链路上被调用，故不需要（也没有）
  // 任何环境变量豁免开关——豁免只会变成关门的后门。
  testPathIgnorePatterns: [
    '/node_modules/',
    // Windows 路径用反斜杠：只匹配文件名结尾、不含目录分隔符，三平台一致生效
    // （实证 v0.4.6 候选构建 windows 腿：`/`-分隔模式失配 → boot-gate 在默认测试被误跑）。
    'compatibility-core-gate\\.test\\.ts$',
    'singbox-check-gate\\.test\\.ts$',
    'android-core-boot-gate\\.test\\.ts$',
  ],
  moduleNameMapper: {
    '^@shared/(.*)$': '<rootDir>/src/shared/$1',
    '^@/(.*)$': '<rootDir>/web/src/$1',
    '^plist$': '<rootDir>/node_modules/plist/dist/index.js',
  },
  transformIgnorePatterns: [
    '/node_modules/(?![.]pnpm/(?:plist|https-proxy-agent|agent-base|proxy-agent-negotiate)@|(?:plist|https-proxy-agent|agent-base|proxy-agent-negotiate)/)',
  ],
  transform: {
    '^.+\\.[jt]s$': [
      '@swc/jest',
      {
        jsc: {
          parser: { syntax: 'typescript' },
          target: 'es2022',
          experimental: { plugins: [['@swc-contrib/mut-cjs-exports', {}]] },
        },
        module: { type: 'commonjs', lazy: true },
      },
    ],
  },
};
