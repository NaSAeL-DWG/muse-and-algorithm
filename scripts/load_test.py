"""在隔离实例验证本地图片池容量，全部凭据临时生成，禁用真实AI连接。"""

import argparse
import base64
from collections import Counter, deque
from concurrent.futures import ThreadPoolExecutor, as_completed
from contextlib import closing
from http.cookiejar import CookieJar
import json
import os
from pathlib import Path
import secrets
import sqlite3
import subprocess
import threading
import time
from urllib.error import HTTPError, URLError
from urllib.request import HTTPCookieProcessor, Request, build_opener
import uuid


class Client:
    def __init__(self, base):
        self.base = base
        self.opener = build_opener(HTTPCookieProcessor(CookieJar()))
        self.csrf = ""

    def request(self, method, path, data=None, headers=None, raw=None):
        extra = {"Origin": self.base}
        if headers:
            extra.update(headers)
        if method != "GET" and self.csrf:
            extra["X-CSRF-Token"] = self.csrf
        if data is not None:
            raw = json.dumps(data, ensure_ascii=False).encode()
            extra["Content-Type"] = "application/json"
        request = Request(self.base + path, data=raw, method=method, headers=extra)
        try:
            response = self.opener.open(request, timeout=60)
        except HTTPError as error:
            response = error
        with response:
            body = response.read()
            value = json.loads(body) if "application/json" in response.headers.get("Content-Type", "") else body
            return response.status, value

    def require(self, method, path, data=None, expected=(200,), **kwargs):
        status, value = self.request(method, path, data, **kwargs)
        if status not in expected:
            code = value.get("code", "NON_JSON") if isinstance(value, dict) else "NON_JSON"
            raise AssertionError(f"{method} {path}: HTTP {status} {code}")
        return value


class SubmissionLimiter:
    """所有生成POST共用滑动窗口，包括预期拒绝和幂等探针。"""

    def __init__(self, limit):
        self.limit = limit
        self.starts = deque()
        self.history = []
        self.lock = threading.Lock()

    def acquire(self):
        while True:
            with self.lock:
                current = time.monotonic()
                while self.starts and current - self.starts[0] >= 61:
                    self.starts.popleft()
                if len(self.starts) < self.limit:
                    self.starts.append(current)
                    self.history.append(current)
                    return
                wait = 61 - (current - self.starts[0])
            time.sleep(min(wait + 0.01, 0.5))


class LoadRun:
    def __init__(self, base, directory, total, sessions, per_minute):
        self.base = base
        self.directory = directory
        self.total = total
        self.session_count = sessions
        self.limiter = SubmissionLimiter(per_minute)
        self.lock = threading.Lock()
        self.stop = threading.Event()
        self.phase = "初始化"
        self.responses = Counter()
        self.accepted = {}
        self.completed = set()
        self.request_ms = []
        self.accepted_request_ms = []
        self.completion_ms = []
        self.peak_queued = 0
        self.peak_workers = 0
        self.peak_session_active = 0
        self.queue_limit = 5
        self.monitor_errors = []
        self.started = time.monotonic()
        self.workload_started = None
        self.admin = Client(base)
        self.clients = [Client(base) for _ in range(sessions)]

    def progress(self):
        with self.lock:
            return {"phase": self.phase, "elapsedSeconds": round(time.monotonic() - self.started, 2),
                    "accepted": len(self.accepted), "completed": len(self.completed),
                    "responses": dict(self.responses), "peakQueued": self.peak_queued,
                    "peakWorkers": self.peak_workers, "peakSessionActive": self.peak_session_active}

    def reporter(self):
        while not self.stop.wait(50):
            print(json.dumps({"progress": self.progress()}, ensure_ascii=False), flush=True)

    def monitor(self):
        connection = sqlite3.connect(f"file:{self.directory / 'gallery.db'}?mode=ro", uri=True, timeout=2)
        try:
            while not self.stop.wait(0.01):
                try:
                    queued, workers = connection.execute("""
                        SELECT sum(CASE WHEN active=1 AND status<>'UNKNOWN' AND lease_token IS NULL THEN 1 ELSE 0 END),
                               sum(CASE WHEN active=1 AND lease_token IS NOT NULL THEN 1 ELSE 0 END) FROM jobs
                    """).fetchone()
                    active = connection.execute("SELECT max(n) FROM (SELECT count(*) n FROM jobs WHERE active=1 GROUP BY session_hash)").fetchone()[0]
                    with self.lock:
                        self.peak_queued = max(self.peak_queued, queued or 0)
                        self.peak_workers = max(self.peak_workers, workers or 0)
                        self.peak_session_active = max(self.peak_session_active, active or 0)
                        if (queued or 0) > self.queue_limit or (workers or 0) > 2 or (active or 0) > 1:
                            self.monitor_errors.append("采样观察到队列、工作池或单会话约束越界")
                except sqlite3.Error as error:
                    with self.lock:
                        self.monitor_errors.append(type(error).__name__ + ": " + str(error))
        finally:
            connection.close()

    def configure(self, kind, changes):
        path = f"/api/admin/{kind}/config"
        view = self.admin.require("GET", path)
        current = view.get("draft") or view["active"]
        draft = self.admin.require("PUT", path, {**changes, "expectedVersion": current["configVersion"]})
        self.admin.require("POST", path + "/test", {"draftVersion": draft["draftVersion"]})
        return self.admin.require("POST", path + "/activate", {
            "draftVersion": draft["draftVersion"], "expectedActiveVersion": view["active"]["configVersion"],
        })

    def provision(self, password, fixture):
        login = self.admin.require("POST", "/api/admin/login", {"password": password})
        self.admin.csrf = login["csrfToken"]
        activity = self.admin.require("POST", "/api/admin/activities", {"name": "隔离本地池容量验收"})
        self.activity = self.admin.require("PATCH", "/api/admin/activities/" + activity["id"], {
            "status": "OPEN", "publicVisible": True, "expectedVersion": activity["stateVersion"],
        })
        self.style = self.admin.require("POST", "/api/admin/styles", {
            "activityId": activity["id"], "name": "容量验收水彩", "promptTemplate": "水彩校园：{{prompt}}",
            "aspectRatio": "1:1", "enabled": True,
        })
        boundary = "load-" + uuid.uuid4().hex
        parts = []
        for name, value in (("checked", "true"), ("reason", "已视觉核验的原创几何校园素材")):
            parts.append(f'--{boundary}\r\nContent-Disposition: form-data; name="{name}"\r\n\r\n{value}\r\n'.encode())
        parts.extend([f'--{boundary}\r\nContent-Disposition: form-data; name="image"; filename="salon.png"\r\nContent-Type: image/png\r\n\r\n'.encode(),
                      fixture.read_bytes(), f"\r\n--{boundary}--\r\n".encode()])
        self.admin.require("POST", "/api/admin/pool", raw=b"".join(parts), headers={"Content-Type": f"multipart/form-data; boundary={boundary}"})
        self.configure("generation", {"source": "FALLBACK", "concurrency": 2, "queueLimit": 5})
        self.configure("moderation", {"precheck": {"keywordEnabled": True, "aiEnabled": False}, "postcheck": {"aiEnabled": False}})
        for client in self.clients:
            client.csrf = client.require("POST", "/api/session")["csrfToken"]

    def submit(self, index):
        client = self.clients[index % self.session_count]
        key = str(uuid.uuid4())
        payload = {"activityId": self.activity["id"], "styleId": self.style["id"],
                   "nickname": "容量同学", "prompt": f"校园图书馆与秋日树影，第{index}幅想象画"}
        self.limiter.acquire()
        started = time.monotonic()
        status, value = client.request("POST", "/api/generations", payload, headers={"Idempotency-Key": key})
        elapsed = (time.monotonic() - started) * 1000
        code = value.get("code", "") if isinstance(value, dict) else "NON_JSON"
        with self.lock:
            self.request_ms.append(elapsed)
            self.responses[str(status) + (":" + code if code else "")] += 1
            if status == 202:
                self.accepted[value["jobId"]] = (client, started, payload, key)
                self.accepted_request_ms.append(elapsed)
        if status not in (202, 429) or status == 429 and code not in ("QUEUE_FULL", "SESSION_BUSY"):
            raise AssertionError(f"生成提交返回非预期状态: HTTP {status} {code}")
        if status == 202:
            # 立即在该客户端观察完成，不把其他线程的客户端限速等待计入任务时延。
            deadline = time.monotonic() + 90
            while True:
                job = client.require("GET", "/api/generations/" + value["jobId"])
                if job["status"] in ("ERROR", "DENIED", "UNKNOWN"):
                    raise AssertionError("已受理的正常内容进入非成功终态: " + job["status"])
                if job.get("artwork", {}).get("status") == "APPROVED":
                    if job["artwork"]["source"] != "FALLBACK":
                        raise AssertionError("容量验证意外使用了非本地池来源")
                    with self.lock:
                        self.completed.add(value["jobId"])
                        self.completion_ms.append((time.monotonic() - started) * 1000)
                    return value["jobId"]
                if time.monotonic() > deadline:
                    raise AssertionError("已受理任务未在90秒内完成")
                time.sleep(0.05)
        return None

    def batch(self, indexes):
        with ThreadPoolExecutor(max_workers=30) as pool:
            for future in as_completed([pool.submit(self.submit, index) for index in indexes]):
                future.result()
        if len(self.accepted) != len(self.completed):
            raise AssertionError("本批已受理任务仍有未结束记录")

    def run(self):
        self.workload_started = time.monotonic()
        self.phase = "30会话并发与队列上限5"
        self.batch(range(self.session_count))
        initial = self.progress()
        initial["durationSeconds"] = round(time.monotonic() - self.workload_started, 2)
        self.phase = "同会话并发占位"
        # 这些编号映射到同一个匿名Cookie，服务端应在未结束任务期间返回SESSION_BUSY。
        self.batch([self.session_count * number for number in range(1, 9)])
        self.single_session_probe = {
            "accepted": len(self.accepted) - initial["accepted"],
            "sessionBusy": self.responses["429:SESSION_BUSY"] - initial["responses"].get("429:SESSION_BUSY", 0),
        }
        first_id, (client, _, payload, key) = next(iter(self.accepted.items()))
        self.limiter.acquire()
        repeated = client.require("POST", "/api/generations", payload, expected=(202,), headers={"Idempotency-Key": key})
        if repeated["jobId"] != first_id:
            raise AssertionError("已完成任务的重复提交没有复用jobId")
        self.limiter.acquire()
        client.require("POST", "/api/generations", {**payload, "prompt": "另一份校园描述"}, expected=(409,), headers={"Idempotency-Key": key})
        self.configure("generation", {"source": "FALLBACK", "concurrency": 2, "queueLimit": 50})
        self.queue_limit = 50
        self.phase = f"{self.total}件本地池持续负载"
        sequence = self.session_count * 20
        while len(self.accepted) < self.total:
            size = min(self.session_count, self.total - len(self.accepted))
            self.batch(range(sequence, sequence + size))
            sequence += self.session_count
        return initial


def percentile(values, fraction):
    ordered = sorted(values)
    if not ordered:
        return None
    index = (len(ordered) - 1) * fraction
    lower = int(index)
    upper = min(lower + 1, len(ordered) - 1)
    return round(ordered[lower] + (ordered[upper] - ordered[lower]) * (index - lower), 2)


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("--total", type=int, default=300)
    parser.add_argument("--sessions", type=int, default=30)
    parser.add_argument("--per-minute", type=int, default=48)
    args = parser.parse_args()
    if args.total < args.sessions or args.sessions != 30 or not 1 <= args.per_minute <= 50:
        parser.error("本工具固定30会话，total至少30，per-minute需在1到50之间")
    project = Path(__file__).resolve().parents[1]
    backend = project / "backend"
    directory = (backend / "data/load-test").resolve()
    if not directory.is_relative_to(backend.resolve()):
        raise SystemExit("测试目录超出后端范围")
    directory.mkdir(parents=True, exist_ok=False)
    base = "http://127.0.0.1:18082"
    password = secrets.token_urlsafe(24)
    environment = {key: value for key, value in os.environ.items() if not key.startswith(("VITE_AI_", "GALLERY_AI_"))}
    environment.update({"GALLERY_ADMIN_PASSWORD": password, "GALLERY_MASTER_KEY": base64.b64encode(secrets.token_bytes(32)).decode(),
                        "GALLERY_ALLOWED_ORIGINS": base, "GALLERY_COOKIE_SECURE": "false", "GALLERY_ACCEL_PREFIX": "", "GALLERY_ALLOW_HTTP": "false"})
    run = LoadRun(base, directory, args.total, args.sessions, args.per_minute)
    server = None
    log = None
    threads = []
    result = {"result": "FAIL", "source": "FALLBACK", "aiEnabled": False, "target": args.total, "sessionCount": 30}
    try:
        for name, command in (("build", ["go", "build", "-o", str(directory / "server.exe"), "./cmd/server"]),
                              ("migrate", ["go", "run", "./cmd/migrate", "-db", str(directory / "gallery.db")])):
            with (directory / (name + ".log")).open("wb") as output:
                subprocess.run(command, cwd=backend, env=environment, stdout=output, stderr=subprocess.STDOUT, check=True)
            if name == "build":
                metadata = subprocess.run(["go", "version", "-m", str(directory / "server.exe")], cwd=backend,
                                          env=environment, capture_output=True, text=True, check=True).stdout
                (directory / "build-info.log").write_text(metadata, encoding="utf-8")
                result["compilerBaseline"] = metadata.splitlines()[0].rsplit(": ", 1)[-1]
                result["platform"] = os.name
        log = (directory / "server.log").open("wb")
        server = subprocess.Popen([str(directory / "server.exe"), "-addr", "127.0.0.1:18082", "-db", str(directory / "gallery.db"),
                                   "-media", str(directory / "media"), "-env", str(directory / "absent-env"), "-secrets", str(directory / "absent-secrets")],
                                  cwd=backend, env=environment, stdout=log, stderr=subprocess.STDOUT,
                                  creationflags=getattr(subprocess, "CREATE_NO_WINDOW", 0))
        ready = Client(base)
        deadline = time.monotonic() + 30
        while True:
            if server.poll() is not None:
                raise AssertionError("隔离服务启动失败，请查归档server.log")
            try:
                if ready.request("GET", "/api/health/ready")[0] == 200:
                    break
            except (URLError, OSError):
                pass
            if time.monotonic() > deadline:
                raise AssertionError("隔离服务就绪超时")
            time.sleep(0.1)
        run.provision(password, project / "fixtures/fallback/salon-1.png")
        threads = [threading.Thread(target=run.monitor), threading.Thread(target=run.reporter)]
        for thread in threads:
            thread.start()
        result["initialBurst"] = run.run()
        run.stop.set()
        for thread in threads:
            thread.join()
        with closing(sqlite3.connect(directory / "gallery.db")) as connection:
            counts = dict(connection.execute("SELECT status,count(*) FROM jobs GROUP BY status"))
            ai_attempts = connection.execute("SELECT count(*) FROM moderation_attempts").fetchone()[0]
            approved = connection.execute("SELECT count(*) FROM artworks WHERE status='APPROVED' AND source='FALLBACK'").fetchone()[0]
            integrity = connection.execute("PRAGMA integrity_check").fetchone()[0]
        if counts != {"SUCCEEDED": args.total} or approved != args.total or ai_attempts != 0 or integrity != "ok" or run.monitor_errors:
            raise AssertionError("任务、AI隔离、数据库完整性或容量采样不满足预期")
        starts = sorted(run.limiter.history)
        maximum = max(sum(0 <= later - start < 60 for later in starts) for start in starts)
        if maximum > 50:
            raise AssertionError("测试工具超过每分钟50次提交上限")
        result.update({"result": "PASS", "jobStates": counts, "approved": approved, "aiAttempts": ai_attempts,
                       "sqliteIntegrity": integrity, "sqliteMonitorErrors": run.monitor_errors,
                       "maximumSubmissionsIn60Seconds": maximum,
                       "submissionPostCount": len(starts), "singleSessionProbe": run.single_session_probe,
                       "workloadSeconds": round(time.monotonic() - run.workload_started, 2),
                       "submitLatencyMs": {"p50": percentile(run.request_ms, 0.5), "p95": percentile(run.request_ms, 0.95), "p99": percentile(run.request_ms, 0.99)},
                       "acceptedSubmitLatencyMs": {"p50": percentile(run.accepted_request_ms, 0.5), "p95": percentile(run.accepted_request_ms, 0.95), "p99": percentile(run.accepted_request_ms, 0.99)},
                       "acceptedToPublishedMs": {"p50": percentile(run.completion_ms, 0.5), "p95": percentile(run.completion_ms, 0.95), "p99": percentile(run.completion_ms, 0.99)}})
    except Exception as error:
        result["error"] = type(error).__name__ + ": " + str(error)
    finally:
        run.stop.set()
        for thread in threads:
            thread.join(timeout=5)
        if server is not None and server.poll() is None:
            server.terminate()
            try:
                server.wait(timeout=10)
            except subprocess.TimeoutExpired:
                server.kill()
                server.wait(timeout=5)
        if log is not None:
            log.close()
        result.update(run.progress())
        logs = (directory / "server.log").read_text(encoding="utf-8", errors="replace") if (directory / "server.log").exists() else ""
        result["sqliteLockErrorLogCount"] = sum(logs.lower().count(term) for term in ("database is locked", "sqlite_busy", "sqlite_locked"))
        if result["sqliteLockErrorLogCount"]:
            result["result"] = "FAIL"
        (directory / "report.json").write_text(json.dumps(result, ensure_ascii=False, indent=2), encoding="utf-8")
        archive = (project / ".deletedfiles" / ("load-test_" + time.strftime("%Y%m%d-%H%M%S"))).resolve()
        if archive.exists() or not directory.is_relative_to(project) or not archive.is_relative_to(project):
            raise RuntimeError("归档目标校验失败")
        archive.parent.mkdir(exist_ok=True)
        # 同卷rename不会退化为复制后删除；Windows仍有文件占用时保留原目录待归档。
        directory.rename(archive)
        result["archive"] = str(archive)
        print(json.dumps(result, ensure_ascii=False), flush=True)
    raise SystemExit(0 if result["result"] == "PASS" else 1)


if __name__ == "__main__":
    main()
