import json
import unittest
from uuid import uuid4

import httpx
from fastapi.testclient import TestClient

from app.main import create_app
from app.text_fact import SEARCH_STEP_KEY, TEXT_FACT_ANSWER_REVISION, TEXT_FACT_REVISION
from app.tools import GoToolsClient


class TextFactGraphTests(unittest.TestCase):
    def setUp(self):
        self.run_id = str(uuid4())
        self.conversation_id = str(uuid4())
        self.handoff = {
            "run_id": self.run_id, "scope_manifest_ref": self.run_id,
            "execution_epoch": 4, "graph_revision": TEXT_FACT_REVISION, "question": "两段视频各讲了什么？",
            "search_limits": {"member_limit": 2, "hits_per_member": 1},
        }
        self.headers = {"Authorization": "Bearer fixture-token"}

    def member(self, position, text=None):
        version = str(uuid4())
        return {
            "video_id": str(uuid4()), "video_title": f"视频 {position}", "version_id": version, "position": position,
            "status": "searched",
            "result": {
                "version_id": version, "build_id": str(uuid4()), "revision": 1, "modality": "transcript",
                "hits": [] if text is None else [
                    {"segment_id": str(uuid4()), "start_ms": 750, "end_ms": 1250, "content": text, "score": 0.9},
                ],
            },
        }

    def coverage(self, members):
        return {"conversation_id": self.conversation_id, "inaccessible_member_count": 1, "members": members}

    def execute(self, respond, handoff=None, headers=None):
        tools = GoToolsClient("http://127.0.0.1:8080", "fixture-token", transport=httpx.MockTransport(respond))
        with TestClient(create_app("fixture-token", tools=tools)) as client:
            return client.post(
                "/internal/v1/runs/execute", headers=self.headers if headers is None else headers,
                json=self.handoff if handoff is None else handoff,
            )

    def test_research_searches_once_and_preserves_cross_video_citations(self):
        members = [self.member(1, "甲视频原文"), self.member(2, "乙视频原文")]
        calls = []

        def respond(request):
            calls.append(json.loads(request.content))
            self.assertEqual(request.url.path, f"/internal/v1/runs/{self.run_id}/tools/search-transcript")
            return httpx.Response(200, json=self.coverage(members))

        reply = self.execute(respond)
        self.assertEqual(reply.status_code, 200)
        self.assertEqual(reply.headers["Cache-Control"], "no-store")
        self.assertEqual(calls, [{
            "execution_epoch": 4, "step_key": SEARCH_STEP_KEY, "query": self.handoff["question"],
        }])
        result = reply.json()
        self.assertEqual(result["run_id"], self.run_id)
        self.assertEqual(result["execution_epoch"], 4)
        self.assertEqual(result["graph_revision"], TEXT_FACT_REVISION)
        self.assertEqual(result["status"], "evidence_found")
        self.assertNotIn("answer", result)
        self.assertEqual(result["coverage"]["inaccessible_member_count"], 1)
        for member, citation, coverage in zip(members, result["evidence"], result["coverage"]["members"], strict=True):
            hit = member["result"]["hits"][0]
            self.assertEqual(citation, {
                "kind": "transcript", "video_id": member["video_id"], "video_title": member["video_title"],
                "version_id": member["version_id"], "evidence_id": hit["segment_id"], "start_ms": 750, "end_ms": 1250,
                "text": hit["content"],
                "evidence_url": f"/api/v1/runs/{self.run_id}/videos/{member['video_id']}/evidence/transcript/{hit['segment_id']}",
            })
            self.assertEqual(coverage["status"], "searched")
            self.assertEqual(coverage["hit_count"], 1)
            self.assertNotIn("result", coverage)

    def test_zero_hits_keep_coverage_and_bound_the_search_query(self):
        pending = {"video_id": str(uuid4()), "video_title": "未就绪", "version_id": None, "position": 2,
                   "status": "no_version"}

        def respond(request):
            self.assertEqual(json.loads(request.content)["query"], "问" * 2000)
            return httpx.Response(200, json=self.coverage([self.member(1), pending]))

        reply = self.execute(respond, {**self.handoff, "question": " " + "问" * 2500})
        self.assertEqual(reply.status_code, 200)
        result = reply.json()
        self.assertEqual(result["status"], "insufficient_evidence")
        self.assertEqual(result["evidence"], [])
        self.assertEqual([(m["status"], m["hit_count"]) for m in result["coverage"]["members"]],
                         [("searched", 0), ("no_version", 0)])

    def test_bad_execution_requests_do_not_call_go(self):
        def respond(_request):
            self.fail("an invalid execution reached the Go tool")

        self.assertEqual(self.execute(respond, headers={}).status_code, 401)
        self.assertEqual(self.execute(respond, {**self.handoff, "execution_epoch": 0}).status_code, 422)
        self.assertEqual(self.execute(respond, {**self.handoff, "graph_revision": "other"}).status_code, 409)

    def test_tool_failures_are_distinct_from_zero_hits(self):
        for upstream, exposed in ((409, 409), (404, 404), (500, 502)):
            with self.subTest(upstream=upstream):
                reply = self.execute(lambda _request: httpx.Response(upstream, text="private fixture error"))
                self.assertEqual(reply.status_code, exposed)
                self.assertNotIn("private fixture error", reply.text)
                self.assertNotIn("evidence", reply.json())

    def test_answer_uses_first_original_hit_per_video_and_preserves_partial_coverage(self):
        first = self.member(1, "步骤一：打开文件。\n再检查标题。")
        first_hits = first["result"]["hits"]
        first_hits.append({
            "segment_id": str(uuid4()), "start_ms": 1300, "end_ms": 1800, "content": "另一个命中", "score": 0.8,
        })
        second = self.member(2, "第二段素材讲另一种方法。")
        unsearched = {
            "video_id": str(uuid4()), "video_title": "未检索素材", "version_id": str(uuid4()), "position": 3,
            "status": "budget_exhausted",
        }
        calls = []

        def respond(request):
            calls.append(json.loads(request.content)["step_key"])
            return httpx.Response(200, json=self.coverage([first, second, unsearched]))

        reply = self.execute(respond, {
            **self.handoff, "graph_revision": TEXT_FACT_ANSWER_REVISION,
            "search_limits": {"member_limit": 2, "hits_per_member": 2},
        })
        self.assertEqual(reply.status_code, 200)
        self.assertEqual(calls, [SEARCH_STEP_KEY])
        result = reply.json()
        self.assertEqual(result["graph_revision"], TEXT_FACT_ANSWER_REVISION)
        self.assertEqual(result["status"], "evidence_found")
        self.assertEqual(result["answer"]["kind"], "extractive")
        self.assertIn("部分素材未完成检索或不可访问", result["answer"]["message"])
        self.assertEqual([m["hit_count"] for m in result["coverage"]["members"]], [2, 1, 0])
        for item, citation, member in zip(result["answer"]["excerpts"], result["evidence"], [first, second], strict=True):
            hit = member["result"]["hits"][0]
            self.assertEqual(item, {
                "source_type": "source_grounded", "evidence_id": hit["segment_id"], "text": hit["content"],
            })
            self.assertEqual(citation["evidence_id"], item["evidence_id"])
            self.assertEqual(citation["video_id"], member["video_id"])
            self.assertEqual(citation["text"], item["text"])

    def test_answer_distinguishes_zero_hits_from_no_searchable_members(self):
        for status, expected in (("searched", "没有找到可引用的字幕"), ("no_version", "没有素材完成字幕检索")):
            with self.subTest(status=status):
                member = self.member(1) if status == "searched" else {
                    "video_id": str(uuid4()), "video_title": "还在准备", "version_id": None, "position": 1,
                    "status": "no_version",
                }
                reply = self.execute(
                    lambda _request: httpx.Response(200, json=self.coverage([member])),
                    {**self.handoff, "graph_revision": TEXT_FACT_ANSWER_REVISION},
                )
                self.assertEqual(reply.status_code, 200)
                result = reply.json()
                self.assertEqual(result["status"], "insufficient_evidence")
                self.assertEqual(result["answer"]["excerpts"], [])
                self.assertEqual(result["evidence"], [])
                self.assertIn(expected, result["answer"]["message"])
                self.assertEqual(result["coverage"]["members"][0]["status"], status)
