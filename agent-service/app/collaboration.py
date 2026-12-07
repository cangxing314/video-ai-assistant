import asyncio
from dataclasses import dataclass
from decimal import Decimal
import re
from typing import NotRequired, TypedDict

from langgraph.graph import END, START, StateGraph

from app.schemas import (
    CollaborationReport, CollaborativeResult, EvidenceConflict, FrameCitation, FrameObservation,
    RoleReport, RunHandoff, TextFactResult, TranscriptCitation,
)
from app.text_fact import assemble_answer
from app.tools import GoToolError, GoToolsClient


COLLABORATION_REVISION = "collaborative-qa-v1"
EVAL_SINGLE_REVISION = "evaluation-single-v1"
EVAL_FIXED_REVISION = "evaluation-fixed-v1"
EVAL_PLANNED_REVISION = "evaluation-planned-v1"
TIME = re.compile(r"(?<![\d:])(\d{1,4}):([0-5]\d)(?![\d:])")
VISUAL = re.compile(r"画面|图表|截图|屏幕|图像|视觉|\b(?:frame|chart|diagram|screen|visual)\b", re.IGNORECASE)
VIDEO_ONLY = re.compile(r"原话|字幕|视频.{0,4}(?:说了|讲了|提到)|\b(?:in the video|transcript|verbatim)\b", re.IGNORECASE)
WEB_RESEARCH = re.compile(r"联网|网页|外部资料|网上|最新|\b(?:web|online|external sources|latest)\b", re.IGNORECASE)
FACT = re.compile(
    r"(?m)^\s*([\w][\w .-]{0,59})[：:]\s*([+-]?\d+(?:\.\d+)?)[ \t]*([%°\w/]*)(?:[。.!！]|$)",
)


@dataclass(frozen=True)
class RoleTask:
    role: str
    tool: str
    dependencies: tuple[str, ...] = ()


def execution_batches(tasks: tuple[RoleTask, ...]) -> list[list[RoleTask]]:
    allowed = {"research": "search-transcript", "visual": "frame-observations"}
    pending = {task.role: task for task in tasks}
    if not pending or len(pending) != len(tasks):
        raise ValueError("roles must be present and unique")
    for task in tasks:
        if allowed.get(task.role) != task.tool or not set(task.dependencies).issubset(pending):
            raise ValueError("invalid role, tool, or dependency")
    batches = []
    finished = set()
    while pending:
        ready = [task for task in pending.values() if set(task.dependencies).issubset(finished)]
        if not ready:
            raise ValueError("cyclic role dependencies")
        batches.append(ready)
        for task in ready:
            del pending[task.role]
            finished.add(task.role)
    return batches


class CollaborationState(TypedDict):
    run: RunHandoff
    batches: NotRequired[list[list[RoleTask]]]
    query: NotRequired[str]
    follow_up: NotRequired[bool]
    text: NotRequired[TextFactResult]
    frames: NotRequired[list[FrameObservation]]
    reports: NotRequired[list[RoleReport]]
    conflicts: NotRequired[list[EvidenceConflict]]
    follow_up_rounds: NotRequired[int]
    result: NotRequired[CollaborativeResult]


def explicit_window(question: str) -> dict:
    match = TIME.search(question)
    if not match:
        return {}
    time_ms = (int(match[1]) * 60 + int(match[2])) * 1000
    return {"start_ms": max(0, time_ms - 1000), "end_ms": time_ms + 1000}


def visual_window(run: RunHandoff) -> dict:
    explicit = explicit_window(run.question)
    if explicit:
        if run.playback_video_id is not None:
            explicit["video_id"] = str(run.playback_video_id)
        return explicit
    if run.playback_ms is None:
        return {}
    return {"video_id": str(run.playback_video_id), "start_ms": max(0, run.playback_ms - 1000),
            "end_ms": run.playback_ms + 1000}


def fact_values(text: str) -> dict:
    return {
        (label.strip().casefold(), unit.casefold()): (Decimal(value), value + unit)
        for label, value, unit in FACT.findall(text)
    }


def compare_observations(evidence: list[TranscriptCitation], frames: list[FrameObservation]) -> list[EvidenceConflict]:
    conflicts = []
    for frame in frames:
        if frame.uncertain or frame.kind != "ocr":
            continue
        observed = fact_values(frame.text)
        for citation in evidence:
            if frame.video_id != citation.video_id or frame.version_id != citation.version_id or not (
                citation.start_ms * 1000 <= frame.timestamp_us < citation.end_ms * 1000
            ):
                continue
            for key, (subtitle, subtitle_text) in fact_values(citation.text).items():
                if key in observed and observed[key][0] != subtitle:
                    conflicts.append(EvidenceConflict(
                        video_id=frame.video_id, version_id=frame.version_id, topic=key[0],
                        subtitle_evidence_id=citation.evidence_id, frame_analysis_id=frame.analysis_id,
                        subtitle_value=subtitle_text, visual_value=observed[key][1],
                    ))
    return conflicts


def build_collaboration_graph(tools: GoToolsClient, evidence_graph, *, mode="dynamic"):
    async def coordinate(state: CollaborationState):
        run = state["run"]
        question = run.question
        query = question
        follow_up = True
        use_visual = run.visual_enabled and (mode == "fixed" or bool(VISUAL.search(question)))
        if mode == "planned":
            try:
                plan = await tools.plan(run, "coordinator:plan")
            except GoToolError as error:
                if error.status_code == 409:
                    raise
                plan = None
            if plan is not None and plan.get("degraded"):
                plan = None
            if plan is not None:
                use_visual = run.visual_enabled and plan["use_visual"]
                query = plan.get("rewrite_query") or question
                follow_up = plan["follow_up"]
        tasks = (RoleTask("research", "search-transcript"),)
        if use_visual:
            parallel = mode in {"dynamic", "planned"} and bool(visual_window(run))
            tasks += (RoleTask("visual", "frame-observations", () if parallel else ("research",)),)
        return {"batches": execution_batches(tasks), "query": query, "follow_up": follow_up}

    async def collect(state: CollaborationState):
        run = state["run"]
        reports = [RoleReport(role="coordinator", task_id="coordinate", dependencies=[], status="completed")]
        text = None
        frames = []

        async def research():
            search_run = run
            query = state.get("query")
            if query and query != run.question:
                search_run = run.model_copy(update={"question": query})
            result = await evidence_graph.ainvoke({"run": search_run})
            return result["result"]

        async def visual(window):
            try:
                return await tools.frame_observations(run, "visual:frames", **window)
            except GoToolError as error:
                if error.status_code == 409:
                    raise
                return error

        for batch in state["batches"]:
            window = visual_window(run)
            if not window and text is not None and text.evidence:
                citation = text.evidence[0]
                window = {"video_id": str(citation.video_id), "start_ms": citation.start_ms, "end_ms": citation.end_ms}
            outputs = await asyncio.gather(
                *(research() if task.role == "research" else visual(window) for task in batch),
                return_exceptions=True,
            )
            for task, output in zip(batch, outputs, strict=True):
                if isinstance(output, BaseException) and not (task.role == "visual" and isinstance(output, GoToolError) and output.status_code != 409):
                    raise output
                if task.role == "research":
                    text = output
                    reports.append(RoleReport(
                        role="research", task_id=task.role, dependencies=list(task.dependencies),
                        status="completed" if text.evidence else "insufficient",
                        evidence_ids=[citation.evidence_id for citation in text.evidence],
                    ))
                elif isinstance(output, GoToolError):
                    reports.append(RoleReport(
                        role="visual", task_id=task.role, dependencies=list(task.dependencies),
                        status="failed", limitation="frame_observations_unavailable",
                    ))
                else:
                    frames = output
                    reports.append(RoleReport(
                        role="visual", task_id=task.role, dependencies=list(task.dependencies),
                        status="completed" if frames else "insufficient",
                        evidence_ids=[frame.frame_id for frame in frames],
                        limitation=None if frames else "no_saved_frame_observations",
                    ))
        return {"text": text, "frames": frames, "reports": reports}

    async def review(state: CollaborationState):
        frames = list(state["frames"])
        reports = list(state["reports"])
        evidence = state["text"].evidence
        conflicts = compare_observations(evidence, frames)
        if not conflicts or mode == "fixed" or not state.get("follow_up", True):
            return {"conflicts": conflicts, "follow_up_rounds": 0}
        first = next(frame for frame in frames if frame.analysis_id == conflicts[0].frame_analysis_id)
        at_ms = first.timestamp_us // 1000
        try:
            extra = await tools.frame_observations(
                state["run"], "visual:conflict-follow-up", video_id=str(first.video_id),
                start_ms=max(0, at_ms - 1000), end_ms=at_ms + 1000, exclude_frame_id=str(first.frame_id),
            )
        except GoToolError as error:
            if error.status_code == 409:
                raise
            extra = []
            status, limitation = "failed", "follow_up_unavailable"
        else:
            status, limitation = ("completed", None) if extra else ("insufficient", "no_nearby_observation")
        known = {frame.analysis_id for frame in frames}
        frames.extend(frame for frame in extra if frame.analysis_id not in known)
        reports.append(RoleReport(
            role="visual", task_id="visual-follow-up", dependencies=["research", "visual"],
            status=status, limitation=limitation, evidence_ids=[frame.frame_id for frame in extra],
        ))
        return {
            "conflicts": compare_observations(evidence, frames), "follow_up_rounds": 1,
            "frames": frames, "reports": reports,
        }

    def organize(state: CollaborationState):
        run, text = state["run"], state["text"]
        frames = [
            FrameCitation(**frame.model_dump(), evidence_url=(
                f"/api/v1/runs/{run.run_id}/videos/{frame.video_id}/evidence/frame/{frame.frame_id}"
            ))
            for frame in state["frames"]
        ]
        answer = assemble_answer({"run": run, "result": text})["result"].answer
        if frames:
            answer.message += " 本轮已保留可回查的画面观察。"
        incomplete_visual = any(report.role == "visual" and report.status != "completed" for report in state["reports"])
        if incomplete_visual:
            answer.message += " 部分画面证据未能核验。"
        if state["conflicts"]:
            answer.message += " 字幕与画面观察存在差异，保留两边证据。"
        prior = [] if mode == "single" else state["reports"]
        reports = [*prior, RoleReport(
            role="organizer", task_id="organize", dependencies=[report.task_id for report in prior],
            status="completed" if text.evidence or frames else "insufficient",
            limitation="frame_observations_incomplete" if mode == "single" and incomplete_visual else None,
            evidence_ids=[citation.evidence_id for citation in text.evidence] + [frame.frame_id for frame in frames],
        )]
        return {"result": CollaborativeResult(
            run_id=run.run_id, execution_epoch=run.execution_epoch, graph_revision=run.graph_revision,
            status="evidence_found" if text.evidence or frames else "insufficient_evidence",
            coverage=text.coverage, evidence=text.evidence, answer=answer,
            web_lookup=(
                bool(WEB_RESEARCH.search(run.question) or not VIDEO_ONLY.search(run.question))
                if run.web_enabled else None
            ),
            collaboration=CollaborationReport(
                roles=reports, frames=frames, conflicts=state["conflicts"], follow_up_rounds=state["follow_up_rounds"],
            ),
        )}

    builder = StateGraph(CollaborationState)
    if mode == "single":
        async def single_agent(state: CollaborationState):
            planned = {**state, **await coordinate(state)}
            collected = {**planned, **await collect(planned)}
            return organize({**collected, **await review(collected)})

        builder.add_node(single_agent)
        builder.add_edge(START, "single_agent")
        builder.add_edge("single_agent", END)
        return builder.compile()
    for node in (coordinate, collect, review, organize):
        builder.add_node(node)
    builder.add_edge(START, "coordinate")
    builder.add_edge("coordinate", "collect")
    builder.add_edge("collect", "review")
    builder.add_edge("review", "organize")
    builder.add_edge("organize", END)
    return builder.compile()
