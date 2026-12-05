"""Kill an ingest worker after it claims an MP4 in an isolated release project."""

import argparse
import json
import os
from pathlib import Path
import re
import subprocess
import time
from uuid import UUID, uuid4

from release import ROOT
from release_smoke import API, ask, fixture, upload_file, wait_for, wait_for_answer


# The helper runs only in the disposable worker. Its first FFmpeg invocation
# leaves a marker after the worker has acquired the database lease.
HOLD_FFMPEG = """cat > /tmp/rehearsal-ffmpeg <<'EOF'
#!/bin/sh
touch /tmp/rehearsal-entered
sleep 120
exec ffmpeg "$@"
EOF
chmod +x /tmp/rehearsal-ffmpeg
exec worker -role ingest
"""


def rehearse(api, saved, compose, container):
    workers = subprocess.check_output(compose + ["ps", "--status", "running", "-q", "worker"], text=True).splitlines()
    if len(workers) != 1:
        raise RuntimeError("rehearsal needs one running worker in the isolated project")
    api.token = api.call("POST", "/api/v1/auth/login", saved["credentials"])["access_token"]
    subprocess.run(compose + ["stop", "worker"], check=True)
    try:
        subprocess.run(compose + [
            "run", "-d", "--no-deps", "--name", container, "-e", "FFMPEG_PATH=/tmp/rehearsal-ffmpeg",
            "--entrypoint", "sh", "worker", "-ec", HOLD_FFMPEG,
        ], check=True)
        media = upload_file(api, "takeover.mp4", "video/mp4", fixture())
        interrupted = api.call("POST", "/api/v1/videos", {
            "upload_id": media, "title": "Worker takeover MP4", "source_kind": "video",
        }, 202)
        task_id = str(UUID(interrupted["task_ids"][0]))
        task_path = f"/api/v1/tasks/{task_id}"

        def claimed():
            return subprocess.run(
                ["docker", "exec", container, "test", "-f", "/tmp/rehearsal-entered"],
                stdout=subprocess.DEVNULL, stderr=subprocess.DEVNULL,
            ).returncode == 0

        wait_for(claimed, bool, lambda _: False, timeout=35)
        assert api.call("GET", task_path)["status"] == "running"
        subprocess.run(compose + ["start", "worker"], check=True)

        collection = api.call("POST", "/api/v1/collections", {"title": "Worker takeover batch"}, 201)["id"]
        batch_url = f"/api/v1/collections/{collection}/import-batches"
        items = []
        for i in range(4):
            payload = f"1\n00:00:00,000 --> 00:00:02,000\nRehearsal cue {i}\n".encode()
            uploaded = upload_file(api, f"rehearsal-{i}.srt", "application/x-subrip", payload)
            items.append({
                "upload_id": uploaded, "title": f"Worker test {i}", "source_kind": "subtitle",
                "processing_options": ["chapters"],
            })
        batch = api.call("POST", batch_url, {"items": items}, 201)["id"]
        confirmed = api.call("POST", f"/api/v1/import-batches/{batch}/confirm", status=202)

        start = time.monotonic()
        run = str(UUID(ask(api, saved["video_path"], saved["version"])))
        subprocess.run(["docker", "kill", "--signal", "KILL", container], check=True)
        answer = wait_for_answer(api, run)
        answer_ms = round((time.monotonic() - start) * 1000)
        assert answer["result"]["evidence"]
        assert len(confirmed["items"]) == len(items), confirmed
        for task in [task_id] + [item["task_ids"][0] for item in confirmed["items"]]:
            wait_for(
                lambda: api.call("GET", f"/api/v1/tasks/{task}"),
                lambda row: row["status"] == "succeeded",
                lambda row: row["status"] in ("failed", "cancelled"),
                timeout=70,
            )
        for item in confirmed["items"]:
            wait_for(
                lambda: api.call("GET", f"/api/v1/videos/{item['video_id']}")["products"]["chapters"],
                lambda row: row["status"] == "available",
                lambda row: row["status"] == "failed",
                timeout=35,
            )

        attempts = api.call("GET", task_path + "/attempts")["items"]
        assert len(attempts) == 2, attempts
        assert attempts[1]["status"] == "failed" and attempts[1]["error_code"] == "LEASE_EXPIRED", attempts
        assert attempts[0]["status"] == "succeeded", attempts
        version = str(UUID(interrupted["transcript"]["version_id"]))
        query = (
            "SELECT (SELECT COUNT(*) FROM artifacts WHERE kind='source_verified' "
            f"AND version_id='{version}'), "
            "(SELECT TIMESTAMPDIFF(MICROSECOND,r.created_at,a.started_at) "
            "FROM runs r JOIN run_attempts a ON a.run_id=r.id AND a.execution_epoch=1 "
            f"WHERE r.id='{run}')"
        )
        result = subprocess.check_output(compose + [
            "exec", "-T", "mysql", "sh", "-c",
            'MYSQL_PWD="$MYSQL_PASSWORD" mysql -u"$MYSQL_USER" "$MYSQL_DATABASE" -N -e "$1"', "sh", query,
        ], text=True)
        artifact_count, queued_us = map(int, result.split())
        assert artifact_count == 1 and queued_us >= 0, result
        metrics = subprocess.check_output(
            compose + ["exec", "-T", "worker", "curl", "-fsS", "http://127.0.0.1:9092/metrics"], text=True,
        )
        assert 'video_stage_retries_total{stage="ingest_prepare"} 1\n' in metrics, metrics
        print(json.dumps({
            "batch_tasks": len(confirmed["items"]), "attempts": len(attempts), "published_artifacts": artifact_count,
            "answer_elapsed_ms": answer_ms, "answer_queue_ms": queued_us / 1000,
        }), flush=True)
    finally:
        subprocess.run(["docker", "rm", "-f", container], stdout=subprocess.DEVNULL, stderr=subprocess.DEVNULL)
        subprocess.run(compose + ["start", "worker"], check=True)


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("origin")
    parser.add_argument("--env-file", type=Path, required=True)
    parser.add_argument("--project", required=True, help="isolated rehearsal project")
    parser.add_argument("--state", type=Path, required=True, help="state from release_smoke.py")
    args = parser.parse_args()
    if not re.fullmatch(r"[0-9a-f]{40}", os.environ.get("RELEASE_REVISION", "")):
        parser.error("set RELEASE_REVISION to the deployed commit SHA")
    if args.project == "video-assistant-dev":
        parser.error("use an isolated rehearsal project")
    compose = [
        "docker", "compose", "--env-file", str(args.env_file.resolve()), "-p", args.project,
        "-f", str(ROOT / "deploy/compose.yaml"), "-f", str(ROOT / "deploy/compose.release.yaml"),
    ]
    saved = json.loads(args.state.read_text(encoding="utf-8"))
    rehearse(API(args.origin), saved, compose, f"{args.project}-takeover-{uuid4().hex[:12]}")


if __name__ == "__main__":
    main()
