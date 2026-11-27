"""对独立验收实例执行真实 HTTP 全链路检查，测试账户密码从环境变量读取。"""

import argparse
from http.cookiejar import CookieJar
import json
import os
from pathlib import Path
import time
import uuid
from urllib.error import HTTPError
from urllib.parse import urlencode
from urllib.request import build_opener, HTTPCookieProcessor, Request


class Client:
    def __init__(self, base: str):
        self.base = base.rstrip("/")
        self.opener = build_opener(HTTPCookieProcessor(CookieJar()))
        self.csrf = ""
        self.admin_csrf = ""

    def request(self, method: str, path: str, data=None, expected=200, headers=None, raw=None):
        extra = {"Origin": self.base}
        if headers:
            extra.update(headers)
        if method not in ("GET", "HEAD"):
            token = self.admin_csrf if path.startswith("/api/admin/") else self.csrf
            if token:
                extra["X-CSRF-Token"] = token
        if data is not None:
            raw = json.dumps(data).encode()
            extra["Content-Type"] = "application/json"
        request = Request(self.base + path, data=raw, method=method, headers=extra)
        try:
            response = self.opener.open(request, timeout=180)
        except HTTPError as error:
            response = error
        with response:
            body = response.read()
            result = json.loads(body) if "application/json" in response.headers.get("Content-Type", "") else body
            allowed = expected if isinstance(expected, tuple) else (expected,)
            if response.status not in allowed:
                code = result.get("code", "UNKNOWN") if isinstance(result, dict) else "NON_JSON"
                raise AssertionError(f"{method} {path}: {response.status}, {code}; expected {allowed}")
            return result

    def upload(self, file: Path):
        boundary = "salon-" + uuid.uuid4().hex
        chunks = []
        for name, value in (("checked", "true"), ("reason", "原创抽象几何图形，已进行视觉检查")):
            chunks.append(f'--{boundary}\r\nContent-Disposition: form-data; name="{name}"\r\n\r\n{value}\r\n'.encode())
        chunks.append(f'--{boundary}\r\nContent-Disposition: form-data; name="image"; filename="salon.png"\r\nContent-Type: image/png\r\n\r\n'.encode())
        chunks.extend([file.read_bytes(), f"\r\n--{boundary}--\r\n".encode()])
        return self.request("POST", "/api/admin/pool", expected=(200, 201), raw=b"".join(chunks),
                            headers={"Content-Type": f"multipart/form-data; boundary={boundary}"})


def configure(client: Client, kind: str, changes: dict) -> dict:
    path = f"/api/admin/{kind}/config"
    existing = client.request("GET", path)
    draft = existing.get("draft") or existing["active"]
    client.request("PUT", path, {**changes, "expectedVersion": draft["configVersion"]}, expected=(200, 201))
    view = client.request("GET", path)
    version = view["draft"]["configVersion"]
    client.request("POST", path + "/test", {"draftVersion": version})
    return client.request("POST", path + "/activate", {
        "draftVersion": version, "expectedActiveVersion": view["active"]["configVersion"],
    })


def wait_job(client: Client, job_id: str, timeout=180) -> dict:
    deadline = time.monotonic() + timeout
    while time.monotonic() < deadline:
        job = client.request("GET", "/api/generations/" + job_id)
        if job["status"] in ("DENIED", "ERROR", "UNKNOWN"):
            return job
        if job.get("artwork", {}).get("status") == "APPROVED":
            return job
        time.sleep(0.2)
    raise AssertionError("任务未在验收时限内完成")


def run(base: str, password: str, use_ai: bool) -> dict:
    client = Client(base)
    stranger = Client(base)
    assert client.request("GET", "/api/health/ready")["status"] == "ok"
    stranger.request("GET", "/api/admin/activities", expected=401)
    session = client.request("POST", "/api/session", expected=(200, 201))
    client.csrf = session["csrfToken"]
    login = client.request("POST", "/api/admin/login", {"password": password})
    client.admin_csrf = login["csrfToken"]
    name = "自动验收沙龙 " + uuid.uuid4().hex[:8]
    activity = client.request("POST", "/api/admin/activities", {"name": name, "description": "独立验收环境"}, expected=(200, 201))
    activity = client.request("PATCH", "/api/admin/activities/" + activity["id"], {
        "status": "OPEN", "publicVisible": True, "expectedVersion": activity["stateVersion"],
    })
    assert client.request("GET", "/api/activities/current")["id"] == activity["id"]
    style = client.request("POST", "/api/admin/styles", {
        "activityId": activity["id"], "name": "水彩校园", "description": "校园想象",
        "promptTemplate": "温暖的水彩校园绘画：{{prompt}}", "aspectRatio": "1:1", "enabled": True,
    }, expected=(200, 201))
    client.upload(Path(__file__).resolve().parents[1] / "fixtures/fallback/salon-1.png")
    configure(client, "generation", {"source": "FALLBACK", "concurrency": 2, "queueLimit": 50})
    moderation = configure(client, "moderation", {
        "precheck": {"keywordEnabled": True, "aiEnabled": use_ai},
        "postcheck": {"aiEnabled": use_ai},
        **({"model": "gemini-3.5-flash-lite"} if use_ai else {}),
    })
    payload = {"activityId": activity["id"], "styleId": style["id"], "nickname": "小林", "prompt": "秋日图书馆与金色树影"}
    key = str(uuid.uuid4())
    first = client.request("POST", "/api/generations", payload, expected=202, headers={"Idempotency-Key": key})
    repeated = client.request("POST", "/api/generations", payload, expected=202, headers={"Idempotency-Key": key})
    assert first["jobId"] == repeated["jobId"]
    client.request("POST", "/api/generations", {**payload, "prompt": "不同内容"}, expected=409, headers={"Idempotency-Key": key})
    stranger.request("GET", "/api/generations/" + first["jobId"], expected=(401, 404))
    job = wait_job(client, first["jobId"])
    assert job.get("artwork", {}).get("status") == "APPROVED", "正常作品应自动发布"
    artwork = job["artwork"]
    assert artwork["source"] == "FALLBACK"
    assert len(client.request("GET", artwork["imageUrl"])) > 100
    sync = client.request("GET", "/api/screen/sync?" + urlencode({"activityId": activity["id"]}))
    assert "cursor" in sync
    withdrawn = client.request("POST", f"/api/admin/artworks/{artwork['id']}/withdraw", {
        "expectedVersion": artwork["stateVersion"], "reason": "验收撤展访问控制",
    })
    client.request("GET", artwork["imageUrl"], expected=404)
    restored = client.request("POST", f"/api/admin/artworks/{artwork['id']}/restore", {
        "expectedVersion": withdrawn["stateVersion"], "reason": "验收误撤恢复",
    })
    assert len(client.request("GET", restored["imageUrl"])) > 100
    reveal_key = str(uuid.uuid4())
    for _ in range(2):
        client.request("POST", f"/api/admin/artworks/{artwork['id']}/reveal", {
            "expectedVersion": restored["stateVersion"],
        }, expected=(200, 202), headers={"Idempotency-Key": reveal_key})
    original = client.request("GET", "/api/admin/moderation/config")["active"]["configVersion"]
    for _ in range(2):
        assert client.request("POST", "/api/admin/emergency", {"enabled": True})["enabled"]
    assert not client.request("POST", "/api/admin/emergency", {"enabled": False})["enabled"]
    assert client.request("GET", "/api/admin/moderation/config")["active"]["configVersion"] == original
    activity = client.request("PATCH", "/api/admin/activities/" + activity["id"], {
        "status": "ENDED", "expectedVersion": activity["stateVersion"],
    })
    assert client.request("GET", "/api/activities/" + activity["id"])["status"] == "ENDED"
    client.request("POST", "/api/generations", payload, expected=409, headers={"Idempotency-Key": str(uuid.uuid4())})
    activity = client.request("PATCH", "/api/admin/activities/" + activity["id"], {
        "publicVisible": False, "expectedVersion": activity["stateVersion"],
    })
    client.request("GET", restored["imageUrl"], expected=404)
    client.request("GET", "/api/activities/" + activity["id"], expected=404)
    client.request("POST", "/api/admin/logout", {}, expected=(200, 204))
    client.request("GET", "/api/admin/activities", expected=401)
    return {"result": "PASS", "activityId": activity["id"], "jobId": first["jobId"],
            "aiChecksEnabled": use_ai, "moderationConfigVersion": moderation.get("configVersion")}


def main() -> None:
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("--base-url", default="http://127.0.0.1:18080")
    parser.add_argument("--ai", action="store_true", help="使用服务器已配置的测试API，启用AI前后审")
    args = parser.parse_args()
    password = os.environ.get("GALLERY_TEST_PASSWORD", "")
    if not password:
        parser.error("需要通过 GALLERY_TEST_PASSWORD 提供验收实例的管理员密码")
    print(json.dumps(run(args.base_url, password, args.ai), ensure_ascii=False))


if __name__ == "__main__":
    main()
