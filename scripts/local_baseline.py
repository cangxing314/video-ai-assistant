"""Run the video assistant's local-only acceptance baseline."""

from contextlib import ExitStack, contextmanager
from datetime import datetime, timezone
import hashlib
import json
import math
import os
from pathlib import Path
import re
import socket
import subprocess
import sys
import time
from urllib.error import HTTPError, URLError
from urllib.parse import urlsplit
from urllib.request import HTTPRedirectHandler, ProxyHandler, Request, build_opener
from uuid import UUID, uuid4


ROOT = Path(__file__).resolve().parents[1]
LOOPBACK = "127.0.0.1"
OLLAMA = f"http://{LOOPBACK}:11434"
TEXT_MODEL = "qwen2.5vl:3b"
EMBEDDING_MODEL = "nomic-embed-text:latest"
DIMENSION = 768
PORTS = ("MYSQL", "REDIS", "MILVUS", "MILVUS_HEALTH", "MINIO", "MINIO_CONSOLE", "API", "AGENT")
FACT = "The imaginary archive opens only with a cobalt-blue key."
QUESTION = "According to the transcript, which key opens the imaginary archive?"
START_MS = 500
SRT = (
    f"1\n00:00:00,500 --> 00:00:01,500\n{FACT}\n\n"
    "2\n00:00:02,500 --> 00:00:03,500\nThe garden closes at sunset.\n"
)


class BaselineError(RuntimeError):
    pass


def require(condition, message):
    if not condition:
        raise BaselineError(message)


def local_file(base, name, suffixes=None):
    require(isinstance(name, str) and bool(name.strip()) and "://" not in name, "Use local file paths")
    path = Path(name)
    require(not path.drive.startswith(("\\", "//")) and not name.startswith(("\\", "//")),
            "Network folders are outside the local evaluation")
    path = (base / path).resolve()
    require(path.is_file() and (suffixes is None or path.suffix.lower() in suffixes),
            f"Missing or unsupported local file: {path.name}")
    return path


class NoRedirect(HTTPRedirectHandler):
    def redirect_request(self, req, fp, code, msg, headers, newurl):
        return None


class LocalHTTP:
    def __init__(self, base):
        self.base = base
        self.opener = build_opener(ProxyHandler({}), NoRedirect())
        self.token = ""

    def url(self, target):
        if target.startswith("/") and not target.startswith("//"):
            target = self.base + target
        parts = urlsplit(target)
        require(
            parts.scheme == "http" and parts.hostname == LOOPBACK
            and parts.netloc == urlsplit(self.base).netloc and not parts.fragment,
            "Refused an HTTP target outside this local service",
        )
        return target

    def call(self, method, target, data=None, *, status=200, key=None, headers=None, timeout=10):
        url = self.url(target)
        headers = dict(headers or {})
        if self.token:
            headers["Authorization"] = f"Bearer {self.token}"
        if key:
            headers["Idempotency-Key"] = key
        if isinstance(data, dict):
            headers["Content-Type"] = "application/json"
            data = json.dumps(data).encode()
        request = Request(url, data, headers, method=method)
        try:
            response = self.opener.open(request, timeout=timeout)
        except HTTPError as error:
            response = error
        with response:
            require(
                response.status == status,
                f"{method} {urlsplit(url).path} returned HTTP {response.status}, expected {status}",
            )
            body = response.read()
            if response.headers.get_content_type() == "application/json":
                return json.loads(body)
            return body


def local_ports():
    with ExitStack() as stack:
        listeners = {}
        for name in PORTS:
            listener = stack.enter_context(socket.socket())
            listener.bind((LOOPBACK, 0))
            listeners[f"{name}_PORT"] = str(listener.getsockname()[1])
        return listeners


def baseline_env(parent, ports, assets, *, text_model=TEXT_MODEL):
    # Keep only runtime and toolchain settings. Repo, model and proxy settings come from below.
    runtime_vars = {
        "PATH", "PATHEXT", "SYSTEMROOT", "SYSTEMDRIVE", "WINDIR", "COMSPEC",
        "USERPROFILE", "APPDATA", "LOCALAPPDATA", "PROGRAMDATA", "PROGRAMFILES",
        "PROGRAMFILES(X86)", "HOME",
        "TEMP", "TMP", "TMPDIR", "VIRTUAL_ENV", "GOCACHE", "GOMODCACHE", "GOPATH",
        "LANG", "LC_ALL", "XDG_RUNTIME_DIR", "XDG_CONFIG_HOME",
    }
    env = {name: value for name, value in parent.items() if name.upper() in runtime_vars}
    env.update(ports)
    env.update({
        "GOPROXY": "off", "GOSUMDB": "off", "GOTOOLCHAIN": "local", "GOVCS": "*:off",
        "NO_PROXY": f"{LOOPBACK},localhost,::1",
        "MYSQL_DATABASE": "video_baseline", "MYSQL_USER": "video_baseline",
        "MINIO_ROOT_USER": "video_baseline",
        "API_HOST": LOOPBACK, "MYSQL_HOST": LOOPBACK, "REDIS_HOST": LOOPBACK, "MILVUS_HOST": LOOPBACK,
        "PUBLIC_API_URL": f"http://{LOOPBACK}:{ports['API_PORT']}",
        "GO_TOOLS_BASE_URL": f"http://{LOOPBACK}:{ports['API_PORT']}",
        "AGENT_BASE_URL": f"http://{LOOPBACK}:{ports['AGENT_PORT']}",
        "ASSET_STORAGE_DIR": str(assets), "GIN_MODE": "release",
        "QA_INDEX_SYNTHETIC": "false", "EMBEDDING_DIMENSION": str(DIMENSION),
        "TEXT_MODEL_BASE_URL": OLLAMA + "/v1", "TEXT_MODEL_NAME": text_model,
        "EMBEDDING_BASE_URL": OLLAMA + "/v1", "EMBEDDING_MODEL_NAME": EMBEDDING_MODEL,
    })
    for name in ("ASR_MODEL", "VISION_MODEL", "TEXT_MODEL", "EMBEDDING"):
        env[f"{name}_API_KEY"] = ""
        env[f"{name}_KEY_FILE"] = ""
    for name in ("ASR_MODEL", "VISION_MODEL"):
        env[f"{name}_BASE_URL"] = ""
        env[f"{name}_NAME"] = ""
    env.update(BRAVE_SEARCH_API_KEY="", VIDEO_YTDLP_PATH="")
    for name in ("MYSQL_PASSWORD", "MYSQL_ROOT_PASSWORD", "REDIS_PASSWORD",
                 "MINIO_ROOT_PASSWORD", "JWT_SECRET", "INTERNAL_SERVICE_TOKEN"):
        env[name] = uuid4().hex
    return env


def local_model(client, models, name):
    model = next((row for row in models if row["name"] == name), {})
    digest = model.get("digest", "")
    require(
        re.fullmatch(r"[a-f0-9]{64}", digest) and model.get("size", 0) > 0,
        f"Required Ollama model is missing or has no local weights: {name}",
    )
    details = client.call("POST", "/api/show", {"model": name})
    require(
        not any(source.get(key) for source in (model, details) for key in ("remote_host", "remote_model"))
        and not name.endswith("-cloud"),
        f"Refused an Ollama model backed by a remote service: {name}",
    )
    return {"name": name, "sha256": digest}


def wait_for(read, done, timeout, label):
    deadline = time.monotonic() + timeout
    while True:
        value = read()
        if done(value):
            return value
        require(time.monotonic() < deadline, f"Timed out waiting for {label}")
        time.sleep(0.5)


def ready(client):
    try:
        return client.call("GET", "/health/live", timeout=2)
    except (URLError, TimeoutError, BaselineError):
        return None


def stop_process(process):
    if process.poll() is not None:
        return
    process.terminate()
    try:
        process.wait(timeout=8)
    except subprocess.TimeoutExpired:
        process.kill()
        process.wait(timeout=8)


def run_command(command, env, *, cwd=ROOT, log=None, timeout=180):
    with log.open("w", encoding="utf-8") if log else open(os.devnull, "w") as output:
        return subprocess.run(
            command, cwd=cwd, env=env, check=True, text=True, encoding="utf-8", errors="replace",
            stdout=output if log else subprocess.PIPE,
            stderr=subprocess.STDOUT if log else output, timeout=timeout,
        ).stdout


def compose_command(env, project, env_file):
    context = run_command(["docker", "context", "show"], env).strip()
    host = run_command(
        ["docker", "context", "inspect", context, "--format", "{{.Endpoints.docker.Host}}"], env
    ).strip()
    require(host.startswith(("npipe:////./pipe/", "unix:///")), "Docker context must use a local socket")
    run_command(["docker", "compose", "version"], env)
    return ["docker", "--context", context, "compose", "--env-file", env_file,
            "-p", project, "-f", str(ROOT / "deploy/compose.yaml")]


@contextmanager
def step(report, name):
    started = time.monotonic()
    result = {"name": name, "status": "failed"}
    report["checks"].append(result)
    try:
        yield result
        result["status"] = "passed"
        print(f"PASS {name}", flush=True)
    finally:
        result["seconds"] = round(time.monotonic() - started, 2)


def query_mysql(compose, env, sql):
    return run_command(
        compose + ["exec", "-T", "mysql", "sh", "-c",
                   'MYSQL_PWD="$MYSQL_PASSWORD" mysql -u"$MYSQL_USER" "$MYSQL_DATABASE" -N -r -e "$1"', "sh", sql],
        env,
    ).strip()


def index_snapshot(compose, env, version):
    version = str(UUID(version))
    sql = (
        "SELECT p.build_id, p.revision, b.collection_name, b.expected_count, b.config "
        "FROM index_publications p JOIN index_builds b ON b.id=p.build_id "
        f"WHERE p.version_id='{version}' ORDER BY p.revision DESC LIMIT 1"
    )
    row = query_mysql(compose, env, sql)
    require(bool(row), "No published index for the uploaded transcript")
    build, revision, collection, count, raw_config = row.split("\t", 4)
    config = json.loads(raw_config)
    require(
        collection.startswith("transcript_embedding_") and config["Dimension"] == DIMENSION
        and config["RequestedModel"] == EMBEDDING_MODEL and int(count) == 2,
        "Published index did not use the local embedding profile and both transcript segments",
    )
    milvus = LocalHTTP(f"http://{LOOPBACK}:{env['MILVUS_PORT']}")
    vectors = milvus.call("POST", "/v2/vectordb/entities/query", {
        "collectionName": collection, "filter": f'index_build_id == "{UUID(build)}"',
        "outputFields": ["count(*)"], "consistencyLevel": "Strong",
    })
    require(vectors["code"] == 0 and vectors["data"][0]["count(*)"] == int(count),
            "Milvus did not contain both published vectors")
    return {"build_id": build, "revision": int(revision), "collection": collection,
            "segments": int(count), "dimension": config["Dimension"], "metric": config["Metric"],
            "index_type": config["IndexType"], "input_format": config["InputFormat"]}


def source_for_answer(api, run, video, version):
    require(run["status"] == "succeeded", f"Question run ended with status {run['status']}")
    result = run["result"]
    additions = result.get("additions") or {}
    require(
        additions.get("supplement_status") == "completed"
        and "cobalt" in additions.get("supplementary_explanation", "").casefold(),
        f"Local model did not answer with the expected fact (status: {additions.get('supplement_status')})",
    )
    require(not run.get("web_enabled") and not additions.get("web_grounded"), "Web search must stay disabled")
    evidence = {item["evidence_id"]: item for item in result["evidence"]}
    for ref in additions.get("answer_sources", []):
        citation = evidence.get(ref["id"])
        if ref["kind"] != "transcript" or not citation or citation["start_ms"] != START_MS:
            continue
        require(citation["video_id"] == video and citation["version_id"] == version, "Citation points to the wrong material")
        detail = api.call("GET", citation["evidence_url"])
        require(
            detail["video_id"] == video and detail["version_id"] == version
            and detail["start_ms"] == START_MS and detail["end_ms"] == 1500 and FACT in detail["text"],
            "Citation detail did not resolve to the expected original caption",
        )
        return detail
    raise BaselineError("The local answer did not cite the expected transcript timestamp")


def exercise(api, compose, env, fixture, report):
    data = fixture.read_bytes()
    with step(report, "upload_and_extract_embedded_captions") as result:
        credentials = {"account": "local-baseline", "password": uuid4().hex}
        api.call("POST", "/api/v1/auth/register", credentials, status=201)
        api.token = api.call("POST", "/api/v1/auth/login", credentials)["access_token"]
        upload = api.call("POST", "/api/v1/uploads", {
            "filename": fixture.name, "content_type": "video/mp4", "size_bytes": len(data),
            "sha256": hashlib.sha256(data).hexdigest(),
        }, status=201, key="local-upload")
        api.call("PUT", upload["upload_url"], data, status=204, headers=upload["headers"])
        video = api.call("POST", "/api/v1/videos", {
            "upload_id": upload["id"], "title": "Local baseline", "source_kind": "video",
            "processing_options": ["qa_index"],
        }, status=202, key="local-confirm")
        version = video["transcript"]["version_id"]
        path = f"/api/v1/videos/{video['id']}"
        result["fixture_sha256"] = hashlib.sha256(SRT.encode()).hexdigest()

        def await_product(product, timeout):
            def read_status():
                return api.call("GET", path)["products"][product]["status"]

            state = wait_for(read_status, lambda value: value in ("available", "failed", "unavailable"), timeout, product)
            require(state == "available", f"{product} is {state}")

        await_product("transcript", 60)
    with step(report, "publish_local_embedding_index") as result:
        await_product("qa_index", 120)
        result.update(index_snapshot(compose, env, version))
    with step(report, "answer_with_original_caption") as result:
        conversation = api.call("POST", path + "/conversations", {"version_id": version},
                                status=201, key="local-conversation")
        run_id = api.call(
            "POST", f"/api/v1/conversations/{conversation['id']}/messages",
            {"content": QUESTION, "web_enabled": False}, status=202, key="local-question",
        )["run_id"]
        run = wait_for(
            lambda: api.call("GET", f"/api/v1/runs/{run_id}"),
            lambda value: value["status"] in ("succeeded", "partially_succeeded", "failed", "cancelled"),
            75, "question run",
        )
        output = run.get("result") or {}
        additions = output.get("additions") or {}
        result.update(run_status=run["status"], graph_revision=output.get("graph_revision"),
                      supplement_status=additions.get("supplement_status"),
                      transcript_hits=len(output.get("evidence") or []))
        source = source_for_answer(api, run, video["id"], version)
        result.update(start_ms=source["start_ms"], answer_term="cobalt")
    with step(report, "serve_playback_for_cited_version") as result:
        playback = api.call("GET", f"{path}/playback?version_id={version}")
        require(playback["version_id"] == version, "Playback selected the wrong transcript version")
        prefix = api.call("GET", playback["url"], status=206, headers={"Range": "bytes=0-31"})
        require(prefix == data[:32], "Playback range did not return the original video bytes")
        result.update(http_status=206, start_ms=source["start_ms"])
    with step(report, "generate_local_summary") as result:
        api.call("PUT", f"{path}/versions/{version}/processing-options",
                 {"processing_options": ["summary", "qa_index"]})
        await_product("summary", 120)
        summary = api.call("GET", path + "/summary")
        require(summary["model"] == TEXT_MODEL and "cobalt" in summary["summary"].casefold(),
                "Local summary did not include the fixture fact")
        result.update(model=summary["model"], prompt_revision=summary["prompt_revision"])


def run_local(label, run_checks, *, extra_commands=(), visual=False, hybrid=False, grounded_schema=False,
              grounded_no_think=False, transcript_context=False, text_model=TEXT_MODEL, eval_concurrency=1, model_inflight=0):
    run_id = uuid4().hex[:12]
    project = f"video-{label}-{run_id}"
    work = ROOT / ".local" / label / run_id
    work.mkdir(parents=True)
    report_path = ROOT / "evaluation" / "reports" / f"{label}-{run_id}.json"
    report_path.parent.mkdir(parents=True, exist_ok=True)
    report = {"schema_version": 1, "run_at_utc": datetime.now(timezone.utc).isoformat(),
              "status": "failed", "network": "loopback", "eval_concurrency": eval_concurrency, "checks": []}
    started = time.monotonic()
    current = "prepare_local_environment"
    print(f"Logs: {work}", flush=True)
    try:
        with step(report, current) as result:
            env = baseline_env(os.environ, local_ports(), work / "assets", text_model=text_model)
            env["TRANSCRIPT_HYBRID_SEARCH"] = "true" if hybrid else "false"
            env["TRANSCRIPT_CONTEXT_EXPANSION"] = "true" if transcript_context else "false"
            env["TEXT_MODEL_GROUNDED_JSON_SCHEMA"] = "true" if grounded_schema else "false"
            env["TEXT_MODEL_GROUNDED_NO_THINK"] = "true" if grounded_no_think else "false"
            env["EVAL_CONCURRENCY"] = str(max(1, min(32, eval_concurrency)))
            if model_inflight > 0:
                env["MODEL_MAX_INFLIGHT"] = str(model_inflight)
            result["grounded_answer_format"] = "json_schema" if grounded_schema else "prompt"
            result["grounded_no_think"] = grounded_no_think
            if visual:
                env.update(VISION_MODEL_BASE_URL=OLLAMA + "/v1",
                           VISION_MODEL_NAME=os.environ.get("VISION_MODEL_NAME", TEXT_MODEL))
            env_file = work / "baseline.env"
            env_file.write_text("# All baseline settings are supplied by the runner.\n", encoding="utf-8")
            env_file = str(env_file)
            compose = compose_command(env, project, env_file)
            report["revision"] = run_command(["git", "rev-parse", "HEAD"], env).strip()
            report["working_tree_dirty"] = bool(run_command(["git", "status", "--porcelain"], env).strip())
            report["qa_prompt_source_sha256"] = hashlib.sha256(
                (ROOT / "backend/internal/summary/explanation.go").read_text(encoding="utf-8").encode()
            ).hexdigest()
            ollama = LocalHTTP(OLLAMA)
            tags = ollama.call("GET", "/api/tags")["models"]
            result["ollama_version"] = ollama.call("GET", "/api/version")["version"]
            result["text"] = local_model(ollama, tags, text_model)
            if visual and text_model != TEXT_MODEL:
                result["vision"] = local_model(ollama, tags, TEXT_MODEL)
            result["embedding"] = local_model(ollama, tags, EMBEDDING_MODEL)
            vector = ollama.call("POST", "/v1/embeddings", {
                "model": EMBEDDING_MODEL, "input": FACT, "encoding_format": "float",
            }, timeout=90)["data"][0]["embedding"]
            require(len(vector) == DIMENSION and all(math.isfinite(item) for item in vector),
                    "Local Ollama returned an invalid embedding")
            result["embedding"]["dimension"] = DIMENSION
        with step(report, "build_local_commands"):
            backend = ROOT / "backend"
            binaries = {}
            for name in ("api", "worker", *extra_commands):
                binaries[name] = work / (name + (".exe" if os.name == "nt" else ""))
                run_command(["go", "build", "-o", str(binaries[name]), f"./cmd/{name}"],
                            env, cwd=backend, log=work / f"build-{name}.log", timeout=300)
        try:
            with ExitStack() as stack:
                with step(report, "start_isolated_services") as result:
                    run_command(compose + ["up", "--pull", "never", "-d", "--wait", "--wait-timeout", "150"],
                                env, log=work / "compose.log", timeout=185)
                    run_command([str(binaries["api"]), "-env-file", env_file, "-migrate-only"],
                                env, cwd=backend, log=work / "migration.log")
                    result["migration"] = query_mysql(
                        compose, env, "SELECT name FROM schema_migrations WHERE NOT dirty ORDER BY name DESC LIMIT 1"
                    )
                    agent = [sys.executable, "-m", "uvicorn", "app.main:create_app", "--factory",
                             "--host", LOOPBACK, "--port", env["AGENT_PORT"], "--no-access-log"]
                    commands = [(name, [str(binaries[name]), "-env-file", env_file], backend)
                                for name in ("api", "worker")]
                    commands.append(("agent", agent, ROOT / "agent-service"))
                    for name, command, cwd in commands:
                        log = stack.enter_context((work / f"{name}.log").open("wb"))
                        process = subprocess.Popen(
                            command, env=env, cwd=cwd, stdout=log, stderr=subprocess.STDOUT,
                            creationflags=subprocess.CREATE_NO_WINDOW if os.name == "nt" else 0,
                        )
                        stack.callback(stop_process, process)
                    api = LocalHTTP(env["PUBLIC_API_URL"])
                    local_agent = LocalHTTP(env["AGENT_BASE_URL"])
                    wait_for(lambda: ready(api), bool, 40, "Go API")
                    wait_for(lambda: ready(local_agent), bool, 40, "Python Agent")
                    api.call("GET", "/health/ready")
                with step(report, "warm_local_text_model"):
                    request = {
                        "model": text_model, "messages": [{"role": "user", "content": "Reply with OK."}],
                        "max_tokens": 8,
                    }
                    if grounded_no_think:
                        request["reasoning_effort"] = "none"
                    ollama.call("POST", "/v1/chat/completions", request, timeout=90)
                run_checks(api, compose, env, env_file, binaries, work, report)
        finally:
            with step(report, "remove_isolated_services_and_volumes"):
                run_command(compose + ["down", "--volumes", "--timeout", "5"],
                            env, log=work / "cleanup.log", timeout=120)
        report["status"] = "passed"
    except (BaselineError, OSError, ValueError, KeyError, TypeError, subprocess.SubprocessError) as error:
        previous_failure = next((check["name"] for check in report["checks"] if check["status"] == "failed"), current)
        report["error"] = {"stage": previous_failure, "type": type(error).__name__}
        detail = str(error) if isinstance(error, BaselineError) else type(error).__name__
        print(f"FAIL {previous_failure}: {detail}", file=sys.stderr, flush=True)
    finally:
        report["total_seconds"] = round(time.monotonic() - started, 2)
        report_path.write_text(json.dumps(report, indent=2) + "\n", encoding="utf-8")
        print(f"Report: {report_path}", flush=True)
    return int(report["status"] != "passed")


def baseline_checks(api, compose, env, env_file, binaries, work, report):
    with step(report, "prepare_fixture"):
        captions = work / "captions.srt"
        captions.write_bytes(SRT.encode())
        fixture = work / "archive.mp4"
        run_command(["ffmpeg", "-nostdin", "-v", "error", "-f", "lavfi", "-i",
                     "color=black:s=160x90:r=4:d=4", "-i", str(captions),
                     "-map", "0:v:0", "-map", "1:s:0", "-threads", "1",
                     "-c:v", "libx264", "-c:s", "mov_text", str(fixture)],
                    env, log=work / "ffmpeg.log")
    exercise(api, compose, env, fixture, report)


if __name__ == "__main__":
    sys.exit(run_local("local-baseline", baseline_checks, grounded_schema=True))
