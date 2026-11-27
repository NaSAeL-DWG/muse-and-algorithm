"""停服后创建一致性数据快照，并验证或恢复到新的数据目录。"""

import argparse
from contextlib import closing
import hashlib
import json
from pathlib import Path
import shutil
import sqlite3
from datetime import datetime, timezone


def digest(path: Path) -> str:
    result = hashlib.sha256()
    with path.open("rb") as stream:
        for chunk in iter(lambda: stream.read(1024 * 1024), b""):
            result.update(chunk)
    return result.hexdigest()


def check_database(path: Path) -> None:
    with closing(sqlite3.connect(path.as_uri() + "?mode=ro", uri=True)) as database:
        if database.execute("PRAGMA integrity_check").fetchone()[0] != "ok":
            raise RuntimeError("SQLite 完整性验证失败")
        if database.execute("PRAGMA foreign_key_check").fetchone() is not None:
            raise RuntimeError("SQLite 外键验证失败")


def create(data: Path, destination: Path) -> None:
    database_path = data / "gallery.db"
    if not database_path.is_file():
        raise ValueError("数据目录需要包含 gallery.db")
    if destination.exists() or destination.is_relative_to(data):
        raise ValueError("快照路径应为数据目录外的全新目录")
    destination.mkdir(parents=True, mode=0o700)
    # SQLite backup API 包含已提交的 WAL 内容，不依赖直接复制数据库文件。
    with closing(sqlite3.connect(database_path.as_uri() + "?mode=ro", uri=True)) as source:
        with closing(sqlite3.connect(destination / "gallery.db")) as target:
            source.backup(target)
            target.commit()
    for name in ("media", "secrets.json"):
        source = data / name
        target = destination / name
        if source.is_symlink():
            raise ValueError("数据目录中的符号链接需要先转换为实际文件")
        if source.is_dir():
            if any(item.is_symlink() for item in source.rglob("*")):
                raise ValueError("媒体目录不能包含符号链接")
            shutil.copytree(source, target)
        elif source.is_file():
            shutil.copy2(source, target)
            target.chmod(0o600)
    check_database(destination / "gallery.db")
    manifest = {
        "format": 1,
        "createdAt": datetime.now(timezone.utc).isoformat(),
        "files": {
            path.relative_to(destination).as_posix(): digest(path)
            for path in sorted(destination.rglob("*")) if path.is_file()
        },
    }
    (destination / "backup-manifest.json").write_text(json.dumps(manifest, indent=2) + "\n", encoding="utf-8")
    print(f"快照已创建并验证：{destination}")


def verify(snapshot: Path) -> dict:
    manifest = json.loads((snapshot / "backup-manifest.json").read_text(encoding="utf-8"))
    if manifest.get("format") != 1 or "gallery.db" not in manifest.get("files", {}):
        raise ValueError("快照清单格式不受支持")
    for relative, expected in manifest["files"].items():
        file_path = (snapshot / relative).resolve()
        if not file_path.is_relative_to(snapshot) or not file_path.is_file():
            raise ValueError("快照文件缺失或路径越界")
        if digest(file_path) != expected:
            raise ValueError(f"快照内容校验失败：{relative}")
    check_database(snapshot / "gallery.db")
    print(f"快照验证通过，共 {len(manifest['files'])} 个文件")
    return manifest


def restore(snapshot: Path, destination: Path) -> None:
    manifest = verify(snapshot)
    if destination.exists() or destination.is_relative_to(snapshot):
        raise ValueError("恢复路径必须是快照目录外的全新目录")
    destination.mkdir(parents=True, mode=0o700)
    for relative in manifest["files"]:
        target = destination / relative
        target.parent.mkdir(parents=True, exist_ok=True, mode=0o700)
        shutil.copy2(snapshot / relative, target)
        target.chmod(0o600)
    check_database(destination / "gallery.db")
    print(f"已恢复到新目录：{destination}")


def main() -> None:
    parser = argparse.ArgumentParser(description=__doc__)
    sub = parser.add_subparsers(dest="command", required=True)
    backup_command = sub.add_parser("create")
    backup_command.add_argument("--data", type=Path, required=True)
    backup_command.add_argument("--out", type=Path, required=True)
    backup_command.add_argument("--service-stopped", action="store_true", required=True,
                                help="确认服务已停止，保证图片、配置和数据库来自同一停服时点")
    verify_command = sub.add_parser("verify")
    verify_command.add_argument("snapshot", type=Path)
    restore_command = sub.add_parser("restore")
    restore_command.add_argument("snapshot", type=Path)
    restore_command.add_argument("--out", type=Path, required=True)
    args = parser.parse_args()
    if args.command == "create":
        create(args.data.resolve(), args.out.resolve())
    elif args.command == "verify":
        verify(args.snapshot.resolve())
    else:
        restore(args.snapshot.resolve(), args.out.resolve())


if __name__ == "__main__":
    main()
