"""Run the annotated course baseline against isolated local services."""

import argparse
from collections import Counter
import hashlib
import json
from pathlib import Path
import platform
from statistics import mean
import subprocess
import sys
import time
from uuid import uuid4

from jsonschema import Draft202012Validator

from course_metrics import review_template
from local_baseline import ROOT, TEXT_MODEL, BaselineError, local_file, require, run_command, run_local, step, wait_for


EVAL = ROOT / "evaluation"
LIMIT = 5
KS = (1, 3, LIMIT)
FINISHED = {"succeeded", "cancelled", "completed_with_failures"}
SUFFIXES = {".mp4": ("video", "video/mp4"), ".srt": ("subtitle", "application/x-subrip")}


def load_cases(path, assets, provenance, regression=False):
    validator = Draft202012Validator(json.loads((ROOT / "contracts/eval-case.schema.json").read_text(encoding="utf-8")))
    cases = []
    seen = set()
    splits = {}
    source_splits = {}
    for line_number, line in enumerate(path.read_text(encoding="utf-8-sig").splitlines(), 1):
        if not line.strip():
            continue
        item = json.loads(line)
        if regression and not item.get("case_id", "").endswith(("-01", "-02", "-09")):
            continue
        invalid = next(validator.iter_errors(item), None)
        require(invalid is None, f"Line {line_number} violates the evaluation case schema")
        case_id, alias = item["case_id"], item["input"]["asset_ref"]
        require(case_id not in seen and alias in assets, f"Duplicate case or unknown asset on line {line_number}")
        seen.add(case_id)
        require(splits.setdefault(alias, item["split"]) == item["split"], f"{alias} belongs to both splits")
        for identity in (assets[alias]["sha256"], assets[alias].get("source", "").strip()):
            if identity:
                require(source_splits.setdefault(identity, item["split"]) == item["split"],
                        f"{alias} shares a course or file with the other split")
        require(item["provenance"] == provenance, f"Invalid provenance for {case_id}")
        require(item["category"] in {"qa", "visual", "insufficient_evidence"}, f"{case_id} is outside QA evaluation")
        expected = item["expected"]
        ranges = expected.get("reference_ranges", [])
        duration = assets[alias]["duration_ms"]
        require(all(r["start_ms"] < r["end_ms"] <= duration for r in ranges), f"{case_id} has an invalid time range")
        if item["category"] == "insufficient_evidence":
            require(expected.get("must_abstain") is True, f"{case_id} must define the refusal expectation")
        if not expected.get("must_abstain"):
            require(bool(ranges), f"{case_id} needs at least one reference interval")
            if item["category"] == "visual":
                require(assets[alias]["path"].suffix.lower() == ".mp4" and
                        any(hit_in(point, ranges) for point in assets[alias].get("frame_times_ms", [])),
                        f"{case_id} needs a local MP4 and a prepared frame within a reference interval")
        cases.append(item)
    require(bool(cases), "No evaluation cases were provided")
    return cases


def hit_in(point, ranges):
    return any(interval["start_ms"] <= point < interval["end_ms"] for interval in ranges)


def load_dataset(manifest_path):
    regression = manifest_path is None
    if regression:
        provenance = "synthetic_fixture"
        base = ROOT
        raw_assets = json.loads((EVAL / "fixtures/assets.json").read_text(encoding="utf-8"))
        raw_assets.pop("cache-basics")
        cases_path = EVAL / "datasets/route-regression.jsonl"
    else:
        base = manifest_path.resolve().parent
        manifest = json.loads(manifest_path.read_text(encoding="utf-8-sig"))
        require(manifest["version"] == 1, "Unsupported course manifest version")
        provenance = manifest.get("provenance", "human_verified")
        require(provenance in {"synthetic_fixture", "human_verified", "transcript_derived"},
                "Unknown manifest provenance")
        raw_assets = manifest["assets"]
        cases_path = local_file(base, manifest["cases"], {".jsonl"})
    assets = {}
    for alias, row in raw_assets.items():
        duration = row["duration_ms"]
        require(type(duration) is int and 0 < duration <= 1_800_000, f"{alias} needs a valid duration up to 30 minutes")
        path = local_file(base, row["path"], SUFFIXES)
        frames = row.get("frame_times_ms", [])
        require(isinstance(frames, list) and all(type(ms) is int and 0 <= ms < duration for ms in frames),
                f"{alias} has invalid frame preparation times")
        require(not frames or path.suffix.lower() == ".mp4", f"{alias} needs a video for frame preparation")
        if not regression:
            require(row["permission"]["local_evaluation"] is True
                    and bool(row["permission"]["basis"].strip()) and bool(row["source"].strip()),
                    f"{alias} needs recorded authorization for local evaluation")
        with path.open("rb") as stream:
            digest = hashlib.file_digest(stream, "sha256").hexdigest()
        assets[alias] = dict(row, path=path, sha256=digest, frame_times_ms=sorted(set(frames)))
    cases = load_cases(cases_path, assets, provenance, regression)
    assets = {alias: assets[alias] for alias in sorted({item["input"]["asset_ref"] for item in cases})}
    return assets, cases, provenance


def overlaps(hit, target):
    return hit["start_ms"] < target["end_ms"] and target["start_ms"] < hit["end_ms"]


def search_scores(hits, ranges):
    result = {}
    for k in KS:
        matched = [any(overlaps(hit, target) for hit in hits[:k]) for target in ranges]
        result[f"recall_at_{k}"] = sum(matched) / len(ranges)
        result[f"hit_at_{k}"] = int(any(matched))
    rank = next((rank for rank, hit in enumerate(hits[:LIMIT], 1)
                 if any(overlaps(hit, target) for target in ranges)), None)
    result[f"reciprocal_rank_at_{LIMIT}"] = 1 / rank if rank else 0
    result["missed_ranges"] = [target for target in ranges if not any(overlaps(hit, target) for hit in hits[:LIMIT])]
    return result


def register(api):
    credentials = {"account": "course-evaluation", "password": uuid4().hex}
    owner = api.call("POST", "/api/v1/auth/register", credentials, status=201)["id"]
    api.token = api.call("POST", "/api/v1/auth/login", credentials)["access_token"]
    return owner


def ingest(api, alias, asset):
    path = asset["path"]
    require(0 < path.stat().st_size <= 500 * 2**20, f"{alias} exceeds the local upload size limit")
    data = path.read_bytes()
    digest = hashlib.sha256(data).hexdigest()
    require(digest == asset["sha256"], f"{alias} changed after validation")
    source, content_type = SUFFIXES[path.suffix.lower()]
    upload = api.call("POST", "/api/v1/uploads", {
        "filename": path.name, "content_type": content_type, "size_bytes": len(data), "sha256": digest,
    }, status=201, key=uuid4().hex)
    api.call("PUT", upload["upload_url"], data, status=204, headers=upload["headers"], timeout=150)
    video = api.call("POST", "/api/v1/videos", {
        "upload_id": upload["id"], "title": alias, "source_kind": source, "processing_options": ["qa_index"],
    }, status=202, key=uuid4().hex)
    version = video["transcript"]["version_id"]
    video_path = f"/api/v1/videos/{video['id']}"

    def terminal(detail):
        states = [detail["products"][key]["status"] for key in ("transcript", "qa_index")]
        return states == ["available", "available"] or any(state in {"failed", "unavailable"} for state in states)

    detail = wait_for(lambda: api.call("GET", video_path), terminal, 360, alias)
    require(all(detail["products"][key]["status"] == "available" for key in ("transcript", "qa_index")),
            f"{alias} needs usable subtitles and a published index")
    frames = []
    for position in asset["frame_times_ms"]:
        frame = api.call("POST", video_path + "/frames", {"version_id": version, "at_ms": position}, timeout=45)
        frame_path = f"{video_path}/frames/{frame['id']}/analyses"
        pending = api.call("POST", frame_path, {"version_id": version, "kind": "ocr"}, status=202)

        def read_analysis():
            analyses = api.call("GET", frame_path)["items"] or []
            return next((item for item in analyses if item["task_id"] == pending["task_id"]), {})

        done = wait_for(read_analysis, lambda item: item.get("status") in {"succeeded", "failed", "cancelled"},
                        120, f"{alias} frame OCR")
        require(done["status"] == "succeeded", f"{alias} frame OCR failed ({done.get('error_code')})")
        frames.append({"timestamp_us": frame["timestamp_us"], "model": done["result"]["model"],
                       "prompt_revision": done["result"]["prompt_revision"]})
    return {"video_id": video["id"], "version_id": version, "sha256": digest, "prepared_frames": frames,
            "duration_ms": detail.get("duration_ms", asset["duration_ms"])}


def search_case(item, material, owner, env, env_file, binary):
    expected = item["expected"]
    if item["category"] != "qa" or expected.get("must_abstain"):
        return None
    query = item["input"]["instruction"]
    turns = item["input"].get("conversation", [])
    if turns:
        query = "".join(f"{turn['role']}: {turn['content']}\n" for turn in turns) + "user: " + query
    started = time.monotonic()
    command = [str(binary), "-env-file", env_file, "-embedding", "-owner", owner, "-version", material["version_id"],
               "-milvus-url", f"http://127.0.0.1:{env['MILVUS_PORT']}", "-query=" + query, "-limit", str(LIMIT)]
    if env["TRANSCRIPT_HYBRID_SEARCH"] == "true":
        command.append("-hybrid")
    try:
        result = json.loads(run_command(command, env, cwd=ROOT / "backend", timeout=45))
    except (subprocess.SubprocessError, ValueError) as error:
        return {"status": "error", "error": type(error).__name__}
    require(result["version_id"] == material["version_id"], "The search used the wrong version")
    hits = result["hits"] or []
    return {"status": "succeeded", "elapsed_ms": round(1000 * (time.monotonic() - started)),
            "publication": {k: result[k] for k in ("build_id", "revision")},
            "hits": hits, "scores": search_scores(hits, expected["reference_ranges"])}


def check_citations(api, row):
    output = row.get("output") or {}
    material = row["material"]
    for cite in (output.get("evidence") or []) + transcript_context_cues(output):
        source = api.call("GET", cite["evidence_url"])
        require(cite["video_id"] == source["video_id"] == material["video_id"]
                and cite["version_id"] == source["version_id"] == material["version_id"]
                and cite["start_ms"] == source["start_ms"] < source["end_ms"] == cite["end_ms"],
                "The experiment citation did not resolve to its pinned source")
    for cite in (output.get("collaboration") or {}).get("frames") or []:
        source = api.call("GET", cite["evidence_url"])
        require(cite["video_id"] == source["video_id"] == material["video_id"]
                and cite["version_id"] == source["version_id"] == material["version_id"]
                and cite["timestamp_us"] == source["timestamp_us"] >= 0,
                "The frame citation did not resolve to its pinned source")
    ranked = row.get("ranked_retrieval")
    if ranked and ranked["status"] == "succeeded":
        require(all(value == material["transcript_index"][key] for key, value in ranked["publication"].items()),
                "The measured search did not use the same publication as the experiment")


def transcript_context_cues(output):
    additions = output.get("additions") or {}
    return additions.get("transcript_context") or []


def measure_answer_context(row):
    raw = row["ranked_retrieval"]
    if raw is None:
        return None
    output = row.get("output")
    if output is None:
        return None
    ranges = row["case"]["expected"]["reference_ranges"]
    context = transcript_context_cues(output)
    cues = (output.get("evidence") or [])[:6] + context
    matches = sum(any(overlaps(cue, target) for cue in cues) for target in ranges)
    return {"cue_count": len(cues), "adjacent_cue_count": len(context), "reference_coverage": matches / len(ranges)}


def retrieval_summary(searches):
    successful = [item["scores"] for item in searches if item["status"] == "succeeded"]
    metrics = {key: mean(scores[key] for scores in successful) if successful else None
               for key in [*(f"recall_at_{k}" for k in KS), *(f"hit_at_{k}" for k in KS),
                           f"reciprocal_rank_at_{LIMIT}"]}
    return {"eligible": len(searches), "measured": len(successful), **metrics}


def evaluate(api, env, env_file, binary, report, assets, cases, provenance, split, agent_mode="multi"):
    cases = [item for item in cases if item["split"] == split]
    relevant_assets = {item["input"]["asset_ref"] for item in cases}
    report.update(provenance=provenance, split=split,
                  retrieval_mode="hybrid" if env["TRANSCRIPT_HYBRID_SEARCH"] == "true" else "dense",
                  transcript_context_expansion=env["TRANSCRIPT_CONTEXT_EXPANSION"] == "true",
                  agent_mode=agent_mode, human_review={"reviewed": 0, "correctness": None, "support": None})
    report["host"] = {"system": platform.system(), "machine": platform.machine(), "processor": platform.processor()}
    owner = register(api)
    material = {}
    with step(report, "ingest_course_assets") as stage:
        for alias in sorted(relevant_assets):
            material[alias] = ingest(api, alias, assets[alias])
        stage["assets"] = material
        for item in cases:
            asset = material[item["input"]["asset_ref"]]
            require(all(r["end_ms"] <= asset["duration_ms"] for r in item["expected"].get("reference_ranges", [])),
                    f"{item['case_id']} extends past the imported material")
    with step(report, "measure_ranked_transcript_search") as stage:
        retrieval = {item["case_id"]: search_case(item, material[item["input"]["asset_ref"]], owner,
                                                    env, env_file, binary) for item in cases}
        stage.update(retrieval_summary([item for item in retrieval.values() if item is not None]))
    with step(report, "measure_course_answers") as stage:
        dataset = api.call("POST", "/api/v1/eval/datasets/import", {
            "name": "Local course baseline", "assets": {alias: item["video_id"] for alias, item in material.items()},
            "cases": cases,
        }, status=201, key=uuid4().hex)
        experiment = api.call("POST", "/api/v1/eval/experiments", {
            "dataset_version_id": dataset["version_id"], "agent_mode": agent_mode, "split": split,
            "visual_enabled": any(item["category"] == "visual" for item in cases), "web_enabled": False,
        }, status=202, key=uuid4().hex)
        path = f"/api/v1/eval/experiments/{experiment['id']}"
        result = wait_for(lambda: api.call("GET", path), lambda row: row["status"] in FINISHED,
                          max(90, 30 * len(cases)), "course experiment")
        stage.update(experiment_status=result["status"], status_counts=result["counts"],
                     timings_ms={k: v for k, v in result["metrics"].items() if k.endswith("_ms")})
        report["experiment"] = result
        for row in result["results"]:
            row["ranked_retrieval"] = retrieval[row["case"]["case_id"]]
            check_citations(api, row)
            row["answer_context"] = measure_answer_context(row)
        stage["citations_verified"] = True
        measured = [row["answer_context"] for row in result["results"] if row["answer_context"] is not None]
        if measured:
            stage["answer_context_reference_coverage"] = mean(item["reference_coverage"] for item in measured)
            stage["mean_answer_context_cues"] = mean(item["cue_count"] for item in measured)
        stage["model_status_counts"] = dict(Counter(
            ((row.get("output") or {}).get("additions") or {}).get("supplement_status", "missing")
            for row in result["results"]
        ))


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    source = parser.add_mutually_exclusive_group(required=True)
    source.add_argument("--manifest", type=Path, help="local annotated course manifest")
    source.add_argument("--regression", action="store_true", help="run the tracked synthetic regression subset")
    parser.add_argument("--split", choices=("development", "holdout"), default="development")
    parser.add_argument("--agent-mode", choices=("single", "fixed", "multi", "planned"), default="multi",
                        help="evaluation route: single agent, fixed pipeline, rule-based collaboration or model-planned")
    parser.add_argument("--eval-concurrency", type=int, default=1, help="evaluation worker concurrency (1-32)")
    parser.add_argument("--model-inflight", type=int, default=0, help="override MODEL_MAX_INFLIGHT when > 0")
    parser.add_argument("--hybrid-search", action="store_true", help="compare BM25 and vector rank fusion against dense retrieval")
    parser.add_argument("--grounded-json-schema", action="store_true", help="constrain grounded answers with the local model's JSON Schema mode")
    parser.add_argument("--grounded-no-think", action="store_true", help="disable thinking for supported local reasoning models")
    parser.add_argument("--transcript-context", action="store_true", help="add bounded neighboring cues around the top transcript hits")
    parser.add_argument("--text-model", default=TEXT_MODEL, help="installed local Ollama model for text generation")
    args = parser.parse_args()
    try:
        assets, cases, provenance = load_dataset(args.manifest)
        require(any(item["split"] == args.split for item in cases), "The selected split has no cases")
    except (BaselineError, OSError, ValueError, KeyError, TypeError) as error:
        parser.error(str(error))
    visual = any(assets[item["input"]["asset_ref"]]["frame_times_ms"]
                 for item in cases if item["split"] == args.split)

    def checks(api, _compose, env, env_file, binaries, work, report):
        evaluate(api, env, env_file, binaries["index-preview"], report, assets, cases, provenance, args.split, args.agent_mode)
        review_path = EVAL / "reports" / f"course-evaluation-{work.name}.review.json"
        review_path.write_text(json.dumps(review_template(report["experiment"]), ensure_ascii=False, indent=2) + "\n",
                               encoding="utf-8")
        report["review_template"] = review_path.name

    return run_local("course-evaluation", checks, extra_commands=("index-preview",), visual=visual,
                     hybrid=args.hybrid_search, grounded_schema=args.grounded_json_schema,
                     grounded_no_think=args.grounded_no_think, text_model=args.text_model,
                     transcript_context=args.transcript_context, eval_concurrency=args.eval_concurrency,
                     model_inflight=args.model_inflight)


if __name__ == "__main__":
    sys.exit(main())
