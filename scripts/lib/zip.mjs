/**
 * zip.mjs — Node 内置实现的 zip 解压，替代对宿主 unzip 二进制的依赖。
 *
 * 为什么不用系统 unzip：windows-2022 runner 镜像更新后 unzip 不在 PATH（实测 CI run 48799533255
 * `spawnSync unzip ENOENT`），而 mac/linux 上有 unzip ——同一解压链路跨宿主行为分叉。zip 容器格式
 * 稳定且简单，用 node:zlib 自实现可把「能不能解」变成全平台一致的确定行为，不再依赖 runner 镜像内容。
 *
 * 实现范围（按本仓库消费方需求收敛，不追求通用 unzip 全特性）：
 * - compression method 0(stored) / 8(deflate)；其余 fail-closed（我们的上游资产只会是这两种）。
 * - 中央目录解析 + zip64 extra field(0x0001) 的尺寸/偏移回退；多盘拆分、加密条目不支持（直接 throw）。
 * - CRC32 逐条目校验：与上层 sha256 pin 无关，是解压正确性的自证（损坏/解析错位立即失败）。
 * - zip-slip 防护：拒绝绝对路径、`..` 穿越、盘符路径；symlink 条目按普通文件落地（消费方本来就不依赖）。
 */

import { inflateRawSync } from 'node:zlib';
import { mkdirSync, readFileSync, writeFileSync } from 'node:fs';
import { basename, dirname, join, normalize } from 'node:path';

const EOCD_SIG = 0x06054b50;
const CEN_SIG = 0x02014b50;
const LOC_SIG = 0x04034b50;

const CRC_TABLE = (() => {
  const table = new Uint32Array(256);
  for (let n = 0; n < 256; n += 1) {
    let c = n;
    for (let k = 0; k < 8; k += 1) c = c & 1 ? 0xedb88320 ^ (c >>> 1) : c >>> 1;
    table[n] = c >>> 0;
  }
  return table;
})();

function crc32(bytes) {
  let crc = 0xffffffff;
  for (let i = 0; i < bytes.length; i += 1) crc = CRC_TABLE[(crc ^ bytes[i]) & 0xff] ^ (crc >>> 8);
  return (crc ^ 0xffffffff) >>> 0;
}

function findEocd(buffer) {
  // EOCD 定长 22 字节 + 最长 65535 字节注释；从尾部窗口内倒序扫签名。
  const window = Math.min(buffer.length, 22 + 65535);
  for (let i = buffer.length - 22; i >= buffer.length - window; i -= 1) {
    if (i >= 0 && buffer.readUInt32LE(i) === EOCD_SIG) return i;
  }
  throw new Error('zip 末尾未找到中央目录结束记录（文件损坏或不是 zip）');
}

export function readZipEntries(buffer) {
  const eocd = findEocd(buffer);
  const count = buffer.readUInt16LE(eocd + 10);
  const cdSize = buffer.readUInt32LE(eocd + 12);
  let cdOffset = buffer.readUInt32LE(eocd + 16);
  if (count === 0xffff || cdSize === 0xffffffff || cdOffset === 0xffffffff) {
    throw new Error('zip64 多盘/超大归档不在支持范围（上游资产不会用到）');
  }
  const entries = [];
  for (let n = 0; n < count; n += 1) {
    if (buffer.readUInt32LE(cdOffset) !== CEN_SIG) throw new Error('zip 中央目录损坏');
    const method = buffer.readUInt16LE(cdOffset + 10);
    const crc = buffer.readUInt32LE(cdOffset + 16);
    let compressedSize = buffer.readUInt32LE(cdOffset + 20);
    let uncompressedSize = buffer.readUInt32LE(cdOffset + 24);
    const nameLen = buffer.readUInt16LE(cdOffset + 28);
    const extraLen = buffer.readUInt16LE(cdOffset + 30);
    const commentLen = buffer.readUInt16LE(cdOffset + 32);
    let localOffset = buffer.readUInt32LE(cdOffset + 42);
    const name = buffer.subarray(cdOffset + 46, cdOffset + 46 + nameLen).toString('utf-8');
    const extra = buffer.subarray(cdOffset + 46 + nameLen, cdOffset + 46 + nameLen + extraLen);
    // zip64 extra field(0x0001)：仅当对应 32 位字段为 0xFFFFFFFF 时按序回退读取。
    if (compressedSize === 0xffffffff || uncompressedSize === 0xffffffff || localOffset === 0xffffffff) {
      let p = 0;
      let found = false;
      while (p + 4 <= extra.length) {
        const tag = extra.readUInt16LE(p);
        const size = extra.readUInt16LE(p + 2);
        if (tag === 0x0001) {
          let q = p + 4;
          if (uncompressedSize === 0xffffffff) { uncompressedSize = Number(extra.readBigUInt64LE(q)); q += 8; }
          if (compressedSize === 0xffffffff) { compressedSize = Number(extra.readBigUInt64LE(q)); q += 8; }
          if (localOffset === 0xffffffff) localOffset = Number(extra.readBigUInt64LE(q));
          found = true;
          break;
        }
        p += 4 + size;
      }
      if (!found) throw new Error(`zip64 extra field 缺失：${name}`);
    }
    entries.push({ name, method, crc, compressedSize, uncompressedSize, localOffset });
    cdOffset += 46 + nameLen + extraLen + commentLen;
  }
  return entries;
}

function extractEntry(buffer, entry) {
  if (entry.localOffset + 30 > buffer.length || buffer.readUInt32LE(entry.localOffset) !== LOC_SIG) {
    throw new Error(`zip 本地头损坏：${entry.name}`);
  }
  const nameLen = buffer.readUInt16LE(entry.localOffset + 26);
  const extraLen = buffer.readUInt16LE(entry.localOffset + 28);
  const start = entry.localOffset + 30 + nameLen + extraLen;
  const raw = buffer.subarray(start, start + entry.compressedSize);
  let data;
  if (entry.method === 0) data = Buffer.from(raw);
  else if (entry.method === 8) data = inflateRawSync(raw);
  else throw new Error(`不支持的压缩方式 ${entry.method}：${entry.name}`);
  if (data.length !== entry.uncompressedSize) throw new Error(`解压长度不符：${entry.name}`);
  if (crc32(data) !== entry.crc) throw new Error(`CRC32 校验失败：${entry.name}`);
  return data;
}

function safeTarget(destDir, name) {
  const normalized = normalize(name).replace(/^([/\\])+/, '');
  if (normalized === '..' || normalized.startsWith(`../`) || normalized.startsWith('..\\')) {
    throw new Error(`zip 条目越界（zip-slip）：${name}`);
  }
  if (/^[a-zA-Z]:/.test(normalized) || name.startsWith('/') || name.startsWith('\\')) {
    throw new Error(`zip 条目为绝对路径：${name}`);
  }
  return join(destDir, normalized);
}

/**
 * 解压 zip 到 destDir。
 * options.entries：精确条目名白名单（不写通配——通配语义曾是 unzip 跨平台分叉来源）；缺任一条目即 throw。
 * options.junkPaths：拍平路径（等同于 -j），配合 entries 单文件提取使用。
 */
export function extractZip(archive, destDir, { entries, junkPaths = false } = {}) {
  const buffer = readFileSync(archive);
  const all = readZipEntries(buffer);
  let selected = all.filter((entry) => !entry.name.endsWith('/'));
  if (entries) {
    selected = [];
    for (const want of entries) {
      const found = all.find((entry) => entry.name === want);
      if (!found) throw new Error(`zip 中未找到条目：${want}`);
      selected.push(found);
    }
  }
  mkdirSync(destDir, { recursive: true });
  const written = [];
  for (const entry of selected) {
    const data = extractEntry(buffer, entry);
    const target = junkPaths ? join(destDir, basename(entry.name)) : safeTarget(destDir, entry.name);
    mkdirSync(dirname(target), { recursive: true });
    writeFileSync(target, data);
    written.push(target);
  }
  return written;
}
