/**
 * 跨端统一的文本文件选择:Chromium(Electron)与 Android WebView 都原生支持 <input type="file">,
 * 不再经桌面专有 IPC 弹原生对话框(该通道在 Android 必然抛错——上传按钮在无头端全灭)。
 * 编码分派与桌面历史实现同口径:字节级读取后按 BOM 识别 UTF-16LE(FF FE)/UTF-16BE(FE FF)/UTF-8 BOM(EF BB BF),
 * 直接 utf-8 读 UTF-16 会得到含 NUL 的乱码,解析必然失败。
 */
export interface PickedTextFile {
  canceled?: boolean;
  content?: string;
  fileName?: string;
  error?: 'too_large' | 'read_failed';
}

/** 与订阅解析 MAX_BODY_BYTES 同口径:防超大文件/YAML 锚点炸弹撑爆内存。 */
const MAX_BODY_BYTES = 10 * 1024 * 1024;

function decodeBytes(raw: Uint8Array): string {
  if (raw.length >= 2 && raw[0] === 0xff && raw[1] === 0xfe)
    return new TextDecoder('utf-16le').decode(raw.subarray(2));
  if (raw.length >= 2 && raw[0] === 0xfe && raw[1] === 0xff) {
    // UTF-16BE:TextDecoder 不支持 BE 标签的历史兼容做法——逐单元字节交换后按 LE 解码。
    const swapped = new Uint8Array(raw.length - 2);
    for (let i = 2; i + 1 < raw.length; i += 2) {
      swapped[i - 2] = raw[i + 1];
      swapped[i - 1] = raw[i];
    }
    return new TextDecoder('utf-16le').decode(swapped);
  }
  // utf-8 解码默认剥掉一个前导 BOM(ignoreBOM:false)。
  return new TextDecoder('utf-8').decode(raw);
}

export function pickTextFile(accept: string): Promise<PickedTextFile> {
  const { promise, resolve } = Promise.withResolvers<PickedTextFile>();
  const input = document.createElement('input');
  input.type = 'file';
  input.accept = accept;
  input.style.display = 'none';
  const settle = (result: PickedTextFile) => {
    input.remove();
    resolve(result);
  };
  input.addEventListener('cancel', () => settle({ canceled: true }), { once: true });
  input.addEventListener(
    'change',
    async () => {
      const file = input.files?.[0];
      if (!file) return settle({ canceled: true });
      try {
        if (file.size > MAX_BODY_BYTES) return settle({ error: 'too_large', fileName: file.name });
        const raw = new Uint8Array(await file.arrayBuffer());
        settle({ content: decodeBytes(raw), fileName: file.name });
      } catch {
        settle({ error: 'read_failed', fileName: file.name });
      }
    },
    { once: true }
  );
  input.click();
  return promise;
}
