"""Build and deploy a revision to a single-host Compose environment."""

import argparse
import json
import os
from pathlib import Path
import re
import subprocess
import tarfile
import tempfile


ROOT = Path(__file__).resolve().parents[1]
IMAGES = {"go": "video-assistant-go", "agent": "video-assistant-agent"}
REVISION_LABEL = "org.opencontainers.image.revision"


def build(ref):
    revision = subprocess.check_output(
        ["git", "rev-parse", "--verify", "--end-of-options", f"{ref}^{{commit}}"],
        cwd=ROOT, text=True,
    ).strip()
    with tempfile.TemporaryDirectory(prefix="video-release-") as temp:
        source = Path(temp) / "source"
        archive = Path(temp) / "source.tar"
        subprocess.run(["git", "archive", "-o", str(archive), revision], cwd=ROOT, check=True)
        with tarfile.open(archive) as snapshot:
            snapshot.extractall(source, filter="data")
        for component, image in IMAGES.items():
            if image_revision(image, revision) != revision:
                subprocess.run([
                    "docker", "build", "--build-arg", f"REVISION={revision}",
                    "-t", f"{image}:{revision}", "-f", str(source / "deploy" / f"{component}.Dockerfile"),
                    str(source),
                ], check=True)
    print(f"Built release {revision}", flush=True)


def image_revision(image, revision):
    result = subprocess.run(
        ["docker", "image", "inspect", "--format", "{{json .Config.Labels}}", f"{image}:{revision}"],
        text=True, capture_output=True,
    )
    if result.returncode:
        return None
    return (json.loads(result.stdout) or {}).get(REVISION_LABEL)


def deploy(revision, env_file, project, workers, migrate):
    for image in IMAGES.values():
        if image_revision(image, revision) != revision:
            raise ValueError(f"{image}:{revision} is missing or does not match the requested revision")
    command = [
        "docker", "compose", "--env-file", str(env_file.resolve()), "-p", project,
        "-f", str(ROOT / "deploy" / "compose.yaml"),
        "-f", str(ROOT / "deploy" / "compose.release.yaml"),
    ]
    env = dict(os.environ, RELEASE_REVISION=revision)

    def compose(*args):
        subprocess.run(command + list(args), env=env, check=True)

    compose("up", "-d", "--wait", "--wait-timeout", "180", "mysql", "redis", "milvus")
    if migrate:
        compose("run", "--rm", "--no-deps", "-T", "api", "api", "-migrate-only")
    compose("run", "--rm", "--no-deps", "-T", "api", "api", "-check-schema")
    compose(
        "up", "-d", "--no-deps", "--wait", "--wait-timeout", "90",
        "--scale", f"worker={workers}", "agent", "api", "dispatch", "worker",
    )
    print(f"Deployed release {revision}", flush=True)


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    subparsers = parser.add_subparsers(dest="action", required=True)
    build_parser = subparsers.add_parser("build")
    build_parser.add_argument("ref")
    deploy_parser = subparsers.add_parser("deploy")
    deploy_parser.add_argument("revision")
    deploy_parser.add_argument("--env-file", type=Path, required=True)
    deploy_parser.add_argument("--project", required=True)
    deploy_parser.add_argument("--workers", type=int, default=1)
    deploy_parser.add_argument("--migrate", action="store_true")
    args = parser.parse_args()
    try:
        if args.action == "build":
            build(args.ref)
        else:
            if not re.fullmatch(r"[0-9a-f]{40}", args.revision):
                parser.error("revision must be a full Git commit SHA")
            if args.workers < 1:
                parser.error("--workers must be positive")
            deploy(args.revision, args.env_file, args.project, args.workers, args.migrate)
    except (ValueError, OSError, subprocess.CalledProcessError) as error:
        parser.exit(1, f"Release failed: {error}\n")


if __name__ == "__main__":
    main()
