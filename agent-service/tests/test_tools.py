import json
import unittest
from uuid import uuid4

import httpx
from pydantic import ValidationError

from app.schemas import RunHandoff
from app.tools import GoToolError, GoToolsClient


class GoTranscriptToolTests(unittest.IsolatedAsyncioTestCase):
    def setUp(self):
        run = uuid4()
        self.run = RunHandoff(
            run_id=run, scope_manifest_ref=run, execution_epoch=7,
            graph_revision="fixture", question="问题",
            search_limits={"member_limit": 1, "hits_per_member": 2},
        )
        self.version = str(uuid4())
        self.coverage = {
            "conversation_id": str(uuid4()),
            "inaccessible_member_count": 1,
            "members": [
                {
                    "video_id": str(uuid4()), "video_title": "讲解", "version_id": self.version, "position": 1,
                    "status": "searched",
                    "result": {
                        "version_id": self.version, "modality": "transcript", "build_id": str(uuid4()),
                        "revision": 2,
                        "hits": [
                            {"segment_id": str(uuid4()), "start_ms": 750, "end_ms": 1250, "content": "原字幕", "score": 0.9},
                        ],
                    },
                },
                {
                    "video_id": str(uuid4()), "video_title": "待导入", "version_id": None, "position": 2,
                    "status": "no_version",
                },
            ],
        }

    def client(self, handler):
        return GoToolsClient("http://127.0.0.1:8080", "fixture-token", transport=httpx.MockTransport(handler))

    async def test_sends_execution_identity_and_reads_typed_coverage(self):
        def respond(request):
            self.assertEqual(request.method, "POST")
            self.assertEqual(request.url.path, f"/internal/v1/runs/{self.run.run_id}/tools/search-transcript")
            self.assertEqual(request.headers["Authorization"], "Bearer fixture-token")
            self.assertEqual(json.loads(request.content), {
                "execution_epoch": 7, "step_key": "research:search", "query": "字幕",
            })
            return httpx.Response(200, json=self.coverage)

        coverage = await self.client(respond).search_transcript(self.run, "research:search", "字幕")
        self.assertEqual(coverage.inaccessible_member_count, 1)
        self.assertEqual(coverage.members[0].result.hits[0].content, "原字幕")
        self.assertEqual(coverage.members[1].status, "no_version")
        self.assertIsNone(coverage.members[1].result)

    async def test_handles_conflict_and_redirect_without_exposing_response_body(self):
        for code in (307, 409):
            with self.subTest(code=code):
                calls = 0

                def respond(_request):
                    nonlocal calls
                    calls += 1
                    return httpx.Response(code, text="fixture private response", headers={"Location": "/other"})

                with self.assertRaises(GoToolError) as caught:
                    await self.client(respond).search_transcript(self.run, "research:search", "字幕")
                self.assertEqual(caught.exception.status_code, code)
                self.assertNotIn("fixture private response", str(caught.exception))
                self.assertEqual(calls, 1)

    async def test_rejects_invalid_coverage_and_invalid_request(self):
        self.coverage["members"][0]["result"]["version_id"] = str(uuid4())
        client = self.client(lambda _request: httpx.Response(200, json=self.coverage))
        with self.assertRaisesRegex(GoToolError, "invalid coverage"):
            await client.search_transcript(self.run, "research:search", "字幕")
        with self.assertRaises(ValidationError):
            await client.search_transcript(self.run, "bad key", "字幕")
