from ipaddress import ip_address

import httpx
from pydantic import ValidationError

from app.schemas import FrameObservation, FrameObservationPage, RunHandoff, TranscriptCoverage, TranscriptSearchRequest
from app.service_token import service_token


class GoToolError(RuntimeError):
    def __init__(self, message: str, status_code: int | None = None):
        super().__init__(message)
        self.status_code = status_code


class GoToolsClient:
    def __init__(
        self, base_url: str, token: str | None = None, *, transport: httpx.AsyncBaseTransport | None = None,
    ):
        origin = httpx.URL(base_url)
        if (
            origin.scheme not in {"http", "https"} or not origin.host
            or origin.userinfo or origin.query or origin.fragment or origin.path not in {"", "/"}
        ):
            raise ValueError("the Go Tools base URL must be an HTTP origin")
        if origin.scheme == "http" and origin.host.lower() != "localhost":
            try:
                loopback = ip_address(origin.host).is_loopback
            except ValueError:
                loopback = False
            if not loopback:
                raise ValueError("Go tools require HTTPS outside loopback")
        self._origin = origin
        self._token = service_token(token)
        self._transport = transport

    async def search_transcript(self, run: RunHandoff, step_key: str, query: str) -> TranscriptCoverage:
        payload = TranscriptSearchRequest(execution_epoch=run.execution_epoch, step_key=step_key, query=query)
        response = await self._post(run, "search-transcript", payload.model_dump(mode="json"), "transcript search")
        try:
            return TranscriptCoverage.model_validate_json(response.content)
        except ValidationError:
            raise GoToolError("Go transcript search returned invalid coverage") from None

    async def frame_observations(self, run: RunHandoff, step_key: str, **window) -> list[FrameObservation]:
        payload = {"execution_epoch": run.execution_epoch, "step_key": step_key, **window}
        response = await self._post(run, "frame-observations", payload, "frame observations")
        try:
            return FrameObservationPage.model_validate_json(response.content).items
        except ValidationError:
            raise GoToolError("Go frame observations returned invalid evidence") from None

    async def plan(self, run: RunHandoff, step_key: str) -> dict:
        payload = {"execution_epoch": run.execution_epoch, "step_key": step_key}
        response = await self._post(run, "plan", payload, "agent plan")
        try:
            plan = response.json()
        except ValueError:
            raise GoToolError("Go agent plan returned invalid JSON") from None
        if not isinstance(plan, dict) or not isinstance(plan.get("use_visual"), bool) or not isinstance(plan.get("follow_up"), bool):
            raise GoToolError("Go agent plan returned invalid decisions")
        rewrite = plan.get("rewrite_query")
        if rewrite is not None and not isinstance(rewrite, str):
            raise GoToolError("Go agent plan returned an invalid rewrite_query")
        return plan

    async def _post(self, run: RunHandoff, tool: str, payload: dict, label: str) -> httpx.Response:
        try:
            async with httpx.AsyncClient(
                base_url=self._origin, headers={"Authorization": f"Bearer {self._token}"},
                follow_redirects=False, trust_env=False, timeout=12.0, transport=self._transport,
            ) as client:
                response = await client.post(
                    f"/internal/v1/runs/{run.run_id}/tools/{tool}", json=payload,
                )
        except httpx.HTTPError:
            raise GoToolError(f"Go {label} request failed") from None
        if response.status_code != 200:
            raise GoToolError(f"Go {label} returned HTTP {response.status_code}", response.status_code)
        return response
