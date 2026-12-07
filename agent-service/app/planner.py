import json
import os
from dataclasses import dataclass
from typing import Any

import httpx

from app.schemas import RunHandoff


@dataclass(frozen=True)
class Plan:
    use_visual: bool = False
    rewrite_query: str | None = None
    follow_up: bool = True


PLANNER_INSTRUCTIONS = """You coordinate a video QA run. Decide only whether a saved video frame is needed.
Return one JSON object: {"use_visual": bool, "rewrite_query": string|null, "follow_up": bool}.
Rules:
- If the question asks about a value, label, node, arrow, colour, layout, code, or spatial relation that appears on a slide, chart, diagram or screen, use_visual MUST be true.
- Do not assume the transcript contains the answer. A tree/BST/diagram question normally needs a frame even without the word "frame".
- use_visual=false only for pure terminology or spoken-content questions.
- rewrite_query only for pronouns/vague references; otherwise null.
- follow_up=true only if one extra retrieval could fill a gap.
Examples:
Q: What is the left child of 50? -> {"use_visual": true, "rewrite_query": null, "follow_up": false}
Q: What is a leaf? -> {"use_visual": false, "rewrite_query": null, "follow_up": false}
"""


class Planner:
    def __init__(self, base_url: str, model: str, api_key: str = "", timeout: float = 8.0, transport=None):
        self.base_url = base_url.rstrip("/")
        self.model = model
        self.api_key = api_key
        self.timeout = timeout
        self.transport = transport

    @classmethod
    def from_env(cls) -> "Planner | None":
        base = os.environ.get("TEXT_MODEL_BASE_URL", "").strip()
        model = os.environ.get("TEXT_MODEL_NAME", "").strip()
        if not base or not model:
            return None
        return cls(base, model, os.environ.get("TEXT_MODEL_API_KEY", "").strip())

    async def decide(self, run: RunHandoff) -> Plan | None:
        payload: dict[str, Any] = {
            "model": self.model,
            "temperature": 0,
            "max_tokens": 200,
            "reasoning_effort": "none",
            "messages": [
                {"role": "system", "content": PLANNER_INSTRUCTIONS},
                {"role": "user", "content": json.dumps({
                    "question": run.question,
                    "visual_enabled": run.visual_enabled,
                }, ensure_ascii=False)},
            ],
        }
        headers = {"Content-Type": "application/json"}
        if self.api_key:
            headers["Authorization"] = f"Bearer {self.api_key}"
        try:
            async with httpx.AsyncClient(timeout=self.timeout, trust_env=False, transport=self.transport) as client:
                response = await client.post(f"{self.base_url}/chat/completions", headers=headers, json=payload)
            if response.status_code != 200:
                return None
            content = response.json()["choices"][0]["message"]["content"]
        except (httpx.HTTPError, KeyError, IndexError, TypeError, ValueError):
            return None
        return parse_plan(content, visual_enabled=run.visual_enabled)


def parse_plan(content: str, *, visual_enabled: bool) -> Plan | None:
    start, end = content.find("{"), content.rfind("}")
    if start < 0 or end <= start:
        return None
    try:
        body = json.loads(content[start:end + 1])
    except json.JSONDecodeError:
        return None
    if not isinstance(body, dict) or not isinstance(body.get("use_visual"), bool) or not isinstance(body.get("follow_up"), bool):
        return None
    rewrite = body.get("rewrite_query")
    if rewrite is not None:
        if not isinstance(rewrite, str):
            return None
        rewrite = " ".join(rewrite.split()).strip()
        if not rewrite:
            rewrite = None
        elif len(rewrite) > 200:
            return None
    return Plan(use_visual=visual_enabled and body["use_visual"], rewrite_query=rewrite, follow_up=body["follow_up"])
