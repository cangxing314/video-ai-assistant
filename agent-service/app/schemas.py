from typing import Literal
from uuid import UUID

from pydantic import BaseModel, ConfigDict, Field, field_validator, model_validator


class SearchLimits(BaseModel):
    model_config = ConfigDict(extra="forbid")

    member_limit: int = Field(strict=True, ge=1)
    hits_per_member: int = Field(strict=True, ge=1, le=50)


class RunHandoff(BaseModel):
    model_config = ConfigDict(extra="forbid")

    run_id: UUID
    execution_epoch: int = Field(strict=True, ge=0, le=2**64 - 1)
    graph_revision: str = Field(min_length=1, max_length=64)
    question: str = Field(min_length=1, max_length=8000)
    scope_manifest_ref: UUID
    search_limits: SearchLimits
    playback_ms: int | None = Field(default=None, strict=True, ge=0)
    playback_video_id: UUID | None = None
    web_enabled: bool = Field(default=False, strict=True)
    visual_enabled: bool = Field(default=True, strict=True)

    @field_validator("graph_revision", "question")
    @classmethod
    def require_nonblank(cls, value: str) -> str:
        if not value.strip():
            raise ValueError("must contain non-whitespace characters")
        return value

    @model_validator(mode="after")
    def require_same_run(self) -> "RunHandoff":
        if self.scope_manifest_ref != self.run_id:
            raise ValueError("scope manifest must belong to the requested run")
        if (self.playback_ms is None) != (self.playback_video_id is None):
            raise ValueError("playback position and video must be supplied together")
        return self


class RunValidationReceipt(BaseModel):
    run_id: UUID
    execution_epoch: int
    graph_revision: str
    status: Literal["validated"] = "validated"


class TranscriptSearchRequest(BaseModel):
    model_config = ConfigDict(extra="forbid")

    execution_epoch: int = Field(strict=True, ge=1, le=2**64 - 1)
    step_key: str = Field(min_length=1, max_length=191, pattern=r"^[!-~]+$")
    query: str = Field(min_length=1, max_length=2000)

    @field_validator("query")
    @classmethod
    def require_nonblank(cls, value: str) -> str:
        if not value.strip():
            raise ValueError("query must contain non-whitespace characters")
        return value


class TranscriptHit(BaseModel):
    model_config = ConfigDict(extra="forbid")

    segment_id: UUID
    start_ms: int = Field(strict=True, ge=0)
    end_ms: int = Field(strict=True, ge=1)
    content: str
    score: float = Field(allow_inf_nan=False)


class TranscriptSearchResult(BaseModel):
    model_config = ConfigDict(extra="forbid")

    version_id: UUID
    modality: Literal["transcript"]
    build_id: UUID
    revision: int = Field(strict=True, ge=1)
    hits: list[TranscriptHit]


class TranscriptMemberScope(BaseModel):
    model_config = ConfigDict(extra="forbid")

    video_id: UUID
    video_title: str
    version_id: UUID | None
    position: int = Field(strict=True, ge=1)
    status: Literal["searched", "no_version", "no_published_index", "budget_exhausted", "index_unavailable"]


class TranscriptCoverageMember(TranscriptMemberScope):
    result: TranscriptSearchResult | None = None

    @model_validator(mode="after")
    def require_matching_result(self) -> "TranscriptCoverageMember":
        if (self.status == "searched") != (self.result is not None):
            raise ValueError("search results must match coverage status")
        if self.result is not None and self.result.version_id != self.version_id:
            raise ValueError("search results must match the member version")
        return self


class TranscriptCoverage(BaseModel):
    model_config = ConfigDict(extra="forbid")

    conversation_id: UUID
    inaccessible_member_count: int = Field(strict=True, ge=0)
    members: list[TranscriptCoverageMember]


class TranscriptCitation(BaseModel):
    kind: Literal["transcript"] = "transcript"
    video_id: UUID
    video_title: str
    version_id: UUID
    evidence_id: UUID
    start_ms: int
    end_ms: int
    text: str
    evidence_url: str


class TextFactCoverageMember(TranscriptMemberScope):
    hit_count: int = Field(ge=0)


class TextFactCoverage(BaseModel):
    conversation_id: UUID
    inaccessible_member_count: int = Field(ge=0)
    members: list[TextFactCoverageMember]


class TextFactResult(BaseModel):
    model_config = ConfigDict(extra="forbid")

    run_id: UUID
    execution_epoch: int
    graph_revision: str
    status: Literal["evidence_found", "insufficient_evidence"]
    coverage: TextFactCoverage
    evidence: list[TranscriptCitation]


class TextFactAnswerExcerpt(BaseModel):
    source_type: Literal["source_grounded"] = "source_grounded"
    evidence_id: UUID
    text: str


class TextFactAnswer(BaseModel):
    kind: Literal["extractive"] = "extractive"
    message: str
    excerpts: list[TextFactAnswerExcerpt]


class TextFactAnswerResult(TextFactResult):
    answer: TextFactAnswer


class FrameObservation(BaseModel):
    model_config = ConfigDict(extra="forbid")

    video_id: UUID
    video_title: str
    version_id: UUID
    frame_id: UUID
    analysis_id: UUID
    timestamp_us: int = Field(strict=True, ge=0)
    kind: Literal["ocr", "describe"]
    text: str
    uncertain: bool


class FrameObservationPage(BaseModel):
    items: list[FrameObservation]


class FrameCitation(FrameObservation):
    evidence_url: str


class RoleReport(BaseModel):
    role: Literal["coordinator", "research", "visual", "organizer"]
    task_id: str
    dependencies: list[str]
    status: Literal["completed", "insufficient", "failed"]
    evidence_ids: list[UUID] = Field(default_factory=list)
    limitation: str | None = None


class EvidenceConflict(BaseModel):
    video_id: UUID
    version_id: UUID
    topic: str
    subtitle_evidence_id: UUID
    frame_analysis_id: UUID
    subtitle_value: str
    visual_value: str


class CollaborationReport(BaseModel):
    roles: list[RoleReport]
    frames: list[FrameCitation]
    conflicts: list[EvidenceConflict]
    follow_up_rounds: int


class CollaborativeResult(TextFactAnswerResult):
    collaboration: CollaborationReport
    web_lookup: bool | None = Field(default=None, exclude_if=lambda value: value is None)
