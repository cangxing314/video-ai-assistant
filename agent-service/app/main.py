import asyncio
import os
from secrets import compare_digest

from fastapi import FastAPI, HTTPException, Request
from fastapi.exceptions import RequestValidationError
from fastapi.responses import JSONResponse

from app.collaboration import (
    COLLABORATION_REVISION, EVAL_FIXED_REVISION, EVAL_PLANNED_REVISION, EVAL_SINGLE_REVISION,
    build_collaboration_graph,
)
from app.planner import Planner
from app.schemas import CollaborativeResult, RunHandoff, RunValidationReceipt, TextFactAnswerResult, TextFactResult
from app.service_token import service_token
from app.text_fact import TEXT_FACT_ANSWER_REVISION, TEXT_FACT_REVISION, build_text_fact_graph
from app.tools import GoToolError, GoToolsClient


async def run_until_disconnect(graph, handoff: RunHandoff, request: Request):
    async def wait_for_disconnect():
        while (await request.receive())["type"] != "http.disconnect":
            pass

    graph_task = asyncio.create_task(graph.ainvoke({"run": handoff}))
    disconnected = asyncio.create_task(wait_for_disconnect())
    try:
        done, _ = await asyncio.wait((graph_task, disconnected), return_when=asyncio.FIRST_COMPLETED)
        if graph_task in done:
            return graph_task.result()
        raise HTTPException(409, "run execution ended")
    finally:
        graph_task.cancel()
        disconnected.cancel()
        await asyncio.gather(graph_task, disconnected, return_exceptions=True)


def create_app(token: str | None = None, *, tools: GoToolsClient | None = None) -> FastAPI:
    credential = service_token(token)
    expected = credential.encode("ascii")
    if tools is None:
        tools = GoToolsClient(os.environ.get("GO_TOOLS_BASE_URL", "http://127.0.0.1:8080"), credential)
    evidence_graph = build_text_fact_graph(tools)
    planner = Planner.from_env()
    graphs = {
        TEXT_FACT_REVISION: evidence_graph,
        TEXT_FACT_ANSWER_REVISION: build_text_fact_graph(tools, with_answer=True),
        COLLABORATION_REVISION: build_collaboration_graph(tools, evidence_graph),
        EVAL_SINGLE_REVISION: build_collaboration_graph(tools, evidence_graph, mode="single"),
        EVAL_FIXED_REVISION: build_collaboration_graph(tools, evidence_graph, mode="fixed"),
        EVAL_PLANNED_REVISION: build_collaboration_graph(tools, evidence_graph, mode="planned", planner=planner),
    }

    app = FastAPI(docs_url=None, redoc_url=None, openapi_url=None)

    @app.middleware("http")
    async def authenticate_internal(request: Request, call_next):
        if not request.url.path.startswith("/internal/"):
            return await call_next(request)
        parts = request.headers.get("authorization", "").split()
        if len(parts) != 2 or parts[0].lower() != "bearer" or not compare_digest(parts[1].encode(), expected):
            return JSONResponse(
                {"detail": "authentication required"},
                status_code=401,
                headers={"WWW-Authenticate": "Bearer", "Cache-Control": "no-store"},
            )
        response = await call_next(request)
        response.headers["Cache-Control"] = "no-store"
        return response

    @app.exception_handler(RequestValidationError)
    async def invalid_request(_request: Request, _error: RequestValidationError):
        return JSONResponse({"detail": "invalid run handoff"}, status_code=422)

    @app.get("/health/live")
    async def liveness() -> dict[str, str]:
        return {"status": "ok"}

    @app.post("/internal/v1/runs/validate")
    async def validate_run(handoff: RunHandoff) -> RunValidationReceipt:
        return RunValidationReceipt(
            run_id=handoff.run_id,
            execution_epoch=handoff.execution_epoch,
            graph_revision=handoff.graph_revision,
        )

    @app.post("/internal/v1/runs/execute")
    async def execute_run(handoff: RunHandoff, request: Request) -> CollaborativeResult | TextFactAnswerResult | TextFactResult:
        if handoff.execution_epoch == 0:
            raise HTTPException(422, "execution requires a positive epoch")
        graph = graphs.get(handoff.graph_revision)
        if graph is None:
            raise HTTPException(409, "unsupported graph revision")
        try:
            state = await run_until_disconnect(graph, handoff, request)
        except GoToolError as error:
            if error.status_code == 409:
                raise HTTPException(409, "run execution changed") from None
            if error.status_code == 404:
                raise HTTPException(404, "run scope is unavailable") from None
            raise HTTPException(502, "transcript search failed") from None
        return state["result"]

    return app
