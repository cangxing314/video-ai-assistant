"""Exercise upload, processing, question and export through a release's public API."""

import argparse
from hashlib import sha256
from io import BytesIO
import json
from pathlib import Path
import subprocess
import tempfile
import time
from urllib.parse import urlsplit
from urllib.request import Request, urlopen
from uuid import uuid4
from zipfile import ZipFile


class API:
    def __init__(self, origin):
        self.origin = origin.rstrip("/")
        self.token = ""

    def call(self, method, path, body=None, status=200, headers=None):
        url = self.origin + path if path.startswith("/") else path
        if urlsplit(url)[:2] != urlsplit(self.origin)[:2]:
            raise ValueError("expected a URL on the release origin")
        headers = dict(headers or {})
        if self.token:
            headers.setdefault("Authorization", f"Bearer {self.token}")
        if method == "POST":
            headers["Idempotency-Key"] = uuid4().hex
        if isinstance(body, dict):
            headers["Content-Type"] = "application/json"
            body = json.dumps(body).encode()
        with urlopen(Request(url, body, headers, method=method), timeout=15) as response:
            if response.status != status:
                raise RuntimeError(f"{method} {urlsplit(url).path} returned {response.status}, expected {status}")
            data = response.read()
            return json.loads(data) if response.headers.get_content_type() == "application/json" else data


def wait_for(load, ready, failed, timeout=120):
    deadline = time.monotonic() + timeout
    while True:
        item = load()
        if ready(item):
            return item
        if failed(item) or time.monotonic() >= deadline:
            raise RuntimeError(f"processing failed or timed out: {item!r}")
        time.sleep(.4)


def fixture():
    with tempfile.TemporaryDirectory(prefix="video-smoke-") as temp:
        captions = Path(temp) / "captions.srt"
        captions.write_text(
            "1\n00:00:00,500 --> 00:00:01,500\nOpening\n\n"
            "2\n00:00:22,000 --> 00:00:23,500\nConclusion\n", encoding="utf-8",
        )
        output = Path(temp) / "two-chapters.mp4"
        subprocess.run([
            "ffmpeg", "-nostdin", "-v", "error", "-f", "lavfi",
            "-i", "color=black:s=160x90:r=4:d=24", "-i", str(captions),
            "-map", "0:v:0", "-map", "1:s:0", "-threads", "2",
            "-c:v", "libx264", "-c:s", "mov_text", str(output),
        ], check=True)
        return output.read_bytes()


def verify_saved_media(api, state):
    video = api.call("GET", state["video_path"])
    assert video["transcript"]["version_id"] == state["version"]
    playback = api.call("GET", state["video_path"] + "/playback")
    assert playback["version_id"] == state["version"]
    assert b"ftyp" in api.call("GET", playback["url"])[:32]
    evidence = api.call("GET", state["evidence_url"])
    assert evidence["start_ms"] == state["start_ms"]
    with ZipFile(BytesIO(api.call("GET", state["note_path"] + "/export"))) as archive:
        assert b"Opening" in archive.read("note.md")
        assert any(name.endswith(".jpg") for name in archive.namelist())


def upload_file(api, filename, mime, payload):
    upload = api.call("POST", "/api/v1/uploads", {
        "filename": filename, "content_type": mime,
        "size_bytes": len(payload), "sha256": sha256(payload).hexdigest(),
    }, 201)
    api.call("PUT", upload["upload_url"], payload, 204, upload["headers"])
    return upload["id"]


def ask(api, video_path, version):
    conversation = api.call("POST", video_path + "/conversations", {"version_id": version}, 201)
    messages = f"/api/v1/conversations/{conversation['id']}/messages"
    return api.call("POST", messages, {"content": "Opening"}, 202)["run_id"]


def wait_for_answer(api, run):
    return wait_for(
        lambda: api.call("GET", f"/api/v1/runs/{run}"),
        lambda result: result["status"] == "succeeded",
        lambda result: result["status"] in ("failed", "partially_succeeded", "cancelled"),
    )


def smoke(api, credentials):
    assert api.call("GET", "/workspace/app.js")
    api.call("POST", "/api/v1/auth/register", credentials, 201)
    api.token = api.call("POST", "/api/v1/auth/login", credentials)["access_token"]
    upload = upload_file(api, "two-chapters.mp4", "video/mp4", fixture())
    video = api.call("POST", "/api/v1/videos", {
        "upload_id": upload, "title": "Release smoke fixture", "source_kind": "video",
        "processing_options": ["illustrated_note", "qa_index"],
    }, 202)
    video_path = "/api/v1/videos/" + video["id"]
    products = ("illustrated_note", "qa_index")
    wait_for(
        lambda: api.call("GET", video_path)["products"],
        lambda result: all(result[item]["status"] == "available" for item in products),
        lambda result: any(result[item]["status"] == "failed" for item in (*products, "visual_evidence")),
    )
    version = video["transcript"]["version_id"]
    note = api.call("GET", video_path + "/illustrated-note")
    answer = wait_for_answer(api, ask(api, video_path, version))
    evidence = answer["result"]["evidence"][0]
    assert evidence["version_id"] == version
    state = dict(
        credentials=credentials, video_path=video_path, version=version,
        evidence_url=evidence["evidence_url"], start_ms=evidence["start_ms"],
        note_path="/api/v1/notes/" + note["id"],
    )
    verify_saved_media(api, state)
    return state


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("origin")
    parser.add_argument("--state", type=Path, required=True)
    parser.add_argument("--verify-saved", action="store_true")
    args = parser.parse_args()
    api = API(args.origin)
    api.call("GET", "/health/ready")
    if args.verify_saved:
        state = json.loads(args.state.read_text(encoding="utf-8"))
        api.token = api.call("POST", "/api/v1/auth/login", state["credentials"])["access_token"]
        verify_saved_media(api, state)
    else:
        if args.state.exists():
            parser.error("use a new state file or pass --verify-saved")
        credentials = {"account": "release-" + uuid4().hex[:20], "password": uuid4().hex}
        state = smoke(api, credentials)
        with args.state.open("x", encoding="utf-8") as output:
            json.dump(state, output)
    print("Release smoke passed", flush=True)


if __name__ == "__main__":
    main()
