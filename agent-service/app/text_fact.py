from typing import NotRequired, TypedDict
from uuid import UUID

from langgraph.graph import END, START, StateGraph

from app.schemas import (
    RunHandoff,
    TextFactAnswer,
    TextFactAnswerExcerpt,
    TextFactAnswerResult,
    TextFactCoverage,
    TextFactCoverageMember,
    TextFactResult,
    TranscriptCitation,
)
from app.tools import GoToolsClient


TEXT_FACT_REVISION = "text-fact-v1"
TEXT_FACT_ANSWER_REVISION = "text-fact-v2"
SEARCH_STEP_KEY = "research:fact-transcript"


class TextFactState(TypedDict):
    run: RunHandoff
    result: NotRequired[TextFactResult]


def build_text_fact_graph(tools: GoToolsClient, *, with_answer: bool = False):
    async def research(state: TextFactState) -> dict[str, TextFactResult]:
        run = state["run"]
        coverage = await tools.search_transcript(run, SEARCH_STEP_KEY, run.question.strip()[:2000])
        evidence: list[TranscriptCitation] = []
        members: list[TextFactCoverageMember] = []
        for member in coverage.members:
            search = member.result
            members.append(TextFactCoverageMember(
                video_id=member.video_id, video_title=member.video_title, version_id=member.version_id,
                position=member.position, status=member.status, hit_count=len(search.hits) if search else 0,
            ))
            if search is None:
                continue
            for hit in search.hits:
                evidence.append(TranscriptCitation(
                    video_id=member.video_id, video_title=member.video_title, version_id=search.version_id,
                    evidence_id=hit.segment_id, start_ms=hit.start_ms, end_ms=hit.end_ms, text=hit.content,
                    evidence_url=f"/api/v1/runs/{run.run_id}/videos/{member.video_id}/evidence/transcript/{hit.segment_id}",
                ))
        return {"result": TextFactResult(
            run_id=run.run_id, execution_epoch=run.execution_epoch, graph_revision=run.graph_revision,
            status="evidence_found" if evidence else "insufficient_evidence",
            coverage=TextFactCoverage(
                conversation_id=coverage.conversation_id, inaccessible_member_count=coverage.inaccessible_member_count,
                members=members,
            ),
            evidence=evidence,
        )}

    builder = StateGraph(TextFactState)
    builder.add_node("research", research)
    builder.add_edge(START, "research")
    if with_answer:
        builder.add_node("assemble_answer", assemble_answer)
        builder.add_edge("research", "assemble_answer")
        builder.add_edge("assemble_answer", END)
    else:
        builder.add_edge("research", END)
    return builder.compile()


def assemble_answer(state: TextFactState) -> dict[str, TextFactAnswerResult]:
    result = state["result"]
    first_by_video: dict[UUID, TranscriptCitation] = {}
    for citation in result.evidence:
        first_by_video.setdefault(citation.video_id, citation)
    evidence = list(first_by_video.values())
    coverage = result.coverage
    searched = sum(member.status == "searched" for member in coverage.members)
    if evidence:
        message = "本轮检索找到以下原字幕摘录。"
    elif searched:
        message = "本轮已检索的素材中没有找到可引用的字幕。"
    else:
        message = "本轮没有素材完成字幕检索，证据不足。"
    if searched and (coverage.inaccessible_member_count or searched != len(coverage.members)):
        message += "部分素材未完成检索或不可访问。"

    return {"result": TextFactAnswerResult(
        run_id=result.run_id, execution_epoch=result.execution_epoch, graph_revision=result.graph_revision,
        status=result.status, coverage=coverage, evidence=evidence,
        answer=TextFactAnswer(
            message=message,
            excerpts=[TextFactAnswerExcerpt(evidence_id=citation.evidence_id, text=citation.text) for citation in evidence],
        ),
    )}
