import { randomBytes } from 'node:crypto';
import { mkdir, readFile, writeFile, rename } from 'node:fs/promises';
import path from 'node:path';

// 排他门闩将陈旧锁回收与新锁建立串行化，避免两个启动器同时认领。
export async function acquireLaunchLock(runtime, archive, mode) {
  const lock = path.join(runtime, `${mode}.lock.json`);
  const guard = path.join(runtime, `${mode}.claim.json`);
  const owner = randomBytes(16).toString('hex');
  const identity = { pid: process.pid, owner };
  await mkdir(runtime, { recursive: true });
  await mkdir(archive, { recursive: true });
  async function archiveFile(file) {
    await rename(file, path.join(archive, `${path.basename(file)}.${Date.now()}.${randomBytes(8).toString('hex')}`));
  }
  try {
    await writeFile(guard, JSON.stringify(identity), { flag: 'wx', mode: 0o600 });
  } catch (error) {
    if (error.code === 'EEXIST') throw new Error(`有启动器正在初始化；若上次初始化被强行中断，请确认对应进程已退出后将 ${guard} 移至 .deletedfiles 再试`);
    throw error;
  }
  try {
    try {
      const previous = JSON.parse(await readFile(lock, 'utf8'));
      if (!Number.isInteger(previous.pid) || previous.pid <= 0) throw new Error('启动锁内容无效，请核实并归档该锁文件');
      try {
        process.kill(previous.pid, 0);
        throw new Error(`此启动模式已有进程（PID ${previous.pid}），请先关闭对应终端中的服务`);
      } catch (error) {
        if (error.code !== 'ESRCH') throw error;
      }
      await archiveFile(lock);
    } catch (error) {
      if (error.code !== 'ENOENT') throw error;
    }
    await writeFile(lock, JSON.stringify(identity), { flag: 'wx', mode: 0o600 });
  } finally {
    await archiveFile(guard);
  }
  // 只收尾自己的锁，其他启动器及手工替换的锁保持原状。
  return async () => {
    try {
      const current = JSON.parse(await readFile(lock, 'utf8'));
      if (current.pid === identity.pid && current.owner === owner) await archiveFile(lock);
    } catch (error) {
      if (error.code !== 'ENOENT') throw error;
    }
  };
}
