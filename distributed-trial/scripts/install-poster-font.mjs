#!/usr/bin/env node
// 下载固定版本的思源黑体及许可，验证摘要后保存到独立测试目录。
import { createHash } from 'node:crypto';
import { mkdir, readFile, writeFile } from 'node:fs/promises';
import path from 'node:path';
import { fileURLToPath } from 'node:url';

const root = path.resolve(path.dirname(fileURLToPath(import.meta.url)), '..');
const directory = path.join(root, '.runtime', 'fonts');
const commit = 'f8d157532fbfaeda587e826d4cd5b21a49186f7c';
const files = [
  { name: 'NotoSansCJKsc-Regular.otf', source: 'Sans/OTF/SimplifiedChinese/NotoSansCJKsc-Regular.otf', sha256: '2c76254f6fc379fddfce0a7e84fb5385bb135d3e399294f6eeb6680d0365b74b' },
  { name: 'LICENSE', source: 'Sans/LICENSE', sha256: '6a73f9541c2de74158c0e7cf6b0a58ef774f5a780bf191f2d7ec9cc53efe2bf2' },
];

await mkdir(directory, { recursive: true });
for (const file of files) {
  const destination = path.join(directory, file.name);
  let content;
  try { content = await readFile(destination); }
  catch (error) {
    if (error.code !== 'ENOENT') throw error;
    const response = await fetch(`https://raw.githubusercontent.com/notofonts/noto-cjk/${commit}/${file.source}`, { signal: AbortSignal.timeout(120_000) });
    if (!response.ok) throw new Error(`下载 ${file.name} 失败：HTTP ${response.status}`);
    content = Buffer.from(await response.arrayBuffer());
  }
  if (createHash('sha256').update(content).digest('hex') !== file.sha256) {
    throw new Error(`${file.name} 摘要不符，请核对并将异常文件归档后重新运行`);
  }
  try { await writeFile(destination, content, { flag: 'wx' }); }
  catch (error) { if (error.code !== 'EEXIST') throw error; }
  console.log(`已验证：${destination}`);
}
console.log('本地模拟启动器将自动使用此中文字体；独立部署请设置 TRIAL_POSTER_FONT。');
