import asyncio
import json
import unittest
from uuid import uuid4

import httpx
from fastapi import HTTPException, Request
from fastapi.testclient import TestClient

from app.collaboration import (
    COLLABORATION_REVISION, EVAL_FIXED_REVISION, EVAL_PLANNED_REVISION, EVAL_SINGLE_REVISION, RoleTask,
    execution_batches,
)
from app.main import create_app, run_until_disconnect
from app.tools import GoToolsClient


class DisconnectTests(unittest.IsolatedAsyncioTestCase):
    async def test_execution_cancels_graph_when_go_disconnects(self):
        entered = asyncio.Event()
        stopped = asyncio.Event()
        disconnect = asyncio.Event()

        async def receive():
            await disconnect.wait()
            return {"type": "http.disconnect"}

        class Graph:
            async def ainvoke(self, _state):
                entered.set()
                try:
                    await asyncio.Future()
                finally:
                    stopped.set()

        executing = asyncio.create_task(run_until_disconnect(Graph(), None, Request({"type": "http"}, receive)))
        await asyncio.wait_for(entered.wait(), 1)
        disconnect.set()
        with self.assertRaises(HTTPException) as ended:
            await asyncio.wait_for(executing, 1)
        self.assertEqual(ended.exception.status_code, 409)
        self.assertTrue(stopped.is_set())


class CollaborationTests(unittest.TestCase):
    def setUp(self):
        self.video, self.version, self.cue = (str(uuid4()) for _ in range(3))
        self.frame = {
            "video_id": self.video, "video_title": "实验演示", "version_id": self.version,
            "frame_id": str(uuid4()), "analysis_id": str(uuid4()), "timestamp_us": 875321,
            "kind": "ocr", "text": "产量：20%", "uncertain": False,
        }
        self.transcripts = {"conversation_id": str(uuid4()), "inaccessible_member_count": 0, "members": [{
            "video_id": self.video, "video_title": "实验演示", "version_id": self.version, "position": 1, "status": "searched",
            "result": {"version_id": self.version, "modality": "transcript", "build_id": str(uuid4()), "revision": 1,
                       "hits": [{"segment_id": self.cue, "start_ms": 750, "end_ms": 1250, "content": "产量：10%", "score": 0.9}]},
        }]}

    def execute(self, question, adapter, web_enabled=False, *, revision=COLLABORATION_REVISION, visual_enabled=True):
        run = str(uuid4())
        tools = GoToolsClient("http://127.0.0.1:8080", "fixture-token", transport=httpx.MockTransport(adapter))
        with TestClient(create_app("fixture-token", tools=tools)) as client:
            response = client.post("/internal/v1/runs/execute", headers={"Authorization": "Bearer fixture-token"}, json={
                "run_id": run, "scope_manifest_ref": run, "execution_epoch": 1, "graph_revision": revision,
                "question": question, "search_limits": {"member_limit": 2, "hits_per_member": 4},
                "web_enabled": web_enabled,
                "visual_enabled": visual_enabled,
            })
        self.assertEqual(response.status_code, 200, response.text)
        return response.json()

    def test_benchmark_baselines_share_tools_and_respect_visual_off(self):
        calls = []

        def respond(request):
            step = json.loads(request.content)["step_key"]
            calls.append(step)
            if step == "research:fact-transcript":
                return httpx.Response(200, json=self.transcripts)
            if step == "visual:conflict-follow-up":
                return httpx.Response(200, json={"items": []})
            return httpx.Response(200, json={"items": [self.frame]})

        question = "比较 0:01 的画面和字幕"
        fixed = self.execute(question, respond, revision=EVAL_FIXED_REVISION)
        self.assertEqual(calls, ["research:fact-transcript", "visual:frames"])
        self.assertEqual(fixed["collaboration"]["follow_up_rounds"], 0)
        calls.clear()
        single = self.execute(question, respond, revision=EVAL_SINGLE_REVISION)
        self.assertEqual(calls, ["research:fact-transcript", "visual:frames", "visual:conflict-follow-up"])
        self.assertEqual([role["role"] for role in single["collaboration"]["roles"]], ["organizer"])
        for revision in (EVAL_FIXED_REVISION, EVAL_SINGLE_REVISION, COLLABORATION_REVISION):
            with self.subTest(revision=revision):
                calls.clear()
                value = self.execute(question, respond, revision=revision, visual_enabled=False)
                self.assertEqual(calls, ["research:fact-transcript"])
                self.assertEqual(value["collaboration"]["frames"], [])

    def test_independent_roles_run_in_parallel_and_follow_up_once_on_conflict(self):
        started = set()
        ready = asyncio.Event()
        calls = []

        async def respond(request):
            path = request.url.path.rsplit("/", 1)[-1]
            body = json.loads(request.content)
            calls.append(body["step_key"])
            if body["step_key"] == "visual:conflict-follow-up":
                self.assertEqual(body["exclude_frame_id"], self.frame["frame_id"])
                self.assertEqual(body["video_id"], self.video)
                return httpx.Response(200, json={"items": []})
            started.add(path)
            if len(started) == 2:
                ready.set()
            await asyncio.wait_for(ready.wait(), 2)
            if path == "search-transcript":
                return httpx.Response(200, json=self.transcripts)
            self.assertEqual((body["start_ms"], body["end_ms"]), (0, 2000))
            return httpx.Response(200, json={"items": [self.frame]})

        result = self.execute("比较 0:01 的画面和字幕", respond)
        report = result["collaboration"]
        self.assertEqual(len(calls), 3)
        self.assertEqual(report["follow_up_rounds"], 1)
        self.assertEqual([r["role"] for r in report["roles"]], ["coordinator", "research", "visual", "visual", "organizer"])
        self.assertEqual(report["conflicts"], [{
            "video_id": self.video, "version_id": self.version, "topic": "产量", "subtitle_evidence_id": self.cue,
            "frame_analysis_id": self.frame["analysis_id"], "subtitle_value": "10%", "visual_value": "20%",
        }])
        self.assertIn("保留两边证据", result["answer"]["message"])

    def test_dependent_visual_role_preserves_text_when_frame_tool_fails(self):
        calls = []

        def respond(request):
            body = json.loads(request.content)
            calls.append(body["step_key"])
            if "query" in body:
                return httpx.Response(200, json=self.transcripts)
            self.assertEqual(body["video_id"], self.video)
            self.assertEqual((body["start_ms"], body["end_ms"]), (750, 1250))
            return httpx.Response(502, text="private failure")

        result = self.execute("这些字幕对应的图表是什么？", respond)
        self.assertEqual(calls, ["research:fact-transcript", "visual:frames"])
        self.assertEqual(result["status"], "evidence_found")
        self.assertEqual(result["collaboration"]["roles"][2]["status"], "failed")
        self.assertEqual(result["collaboration"]["roles"][2]["dependencies"], ["research"])
        self.assertEqual(result["answer"]["excerpts"][0]["text"], "产量：10%")

    def test_simple_questions_skip_the_visual_role(self):
        def respond(request):
            self.assertTrue(request.url.path.endswith("/search-transcript"))
            return httpx.Response(200, json=self.transcripts)

        result = self.execute("产量是多少？", respond)
        self.assertEqual([role["role"] for role in result["collaboration"]["roles"]], ["coordinator", "research", "organizer"])
        self.assertEqual(result["collaboration"]["frames"], [])

    def test_web_planning_requires_opt_in_and_respects_video_only_questions(self):
        def respond(request):
            self.assertTrue(request.url.path.endswith("/search-transcript"))
            return httpx.Response(200, json=self.transcripts)

        self.assertNotIn("web_lookup", self.execute("请查网页", respond))
        self.assertIs(self.execute("视频里说了什么？", respond, web_enabled=True)["web_lookup"], False)
        result = self.execute("结合原字幕查找外部资料", respond, web_enabled=True)
        self.assertIs(result["web_lookup"], True)
        self.assertEqual(result["answer"]["excerpts"][0]["text"], "产量：10%")

    def test_aligned_visual_observation_adds_evidence_without_triggering_follow_up(self):
        frame = {**self.frame, "kind": "describe", "text": "图表同时显示两组样本。"}

        def respond(request):
            if request.url.path.endswith("/search-transcript"):
                return httpx.Response(200, json=self.transcripts)
            body = json.loads(request.content)
            self.assertEqual(body["step_key"], "visual:frames")
            self.assertEqual((body["video_id"], body["start_ms"], body["end_ms"]), (self.video, 750, 1250))
            return httpx.Response(200, json={"items": [frame]})

        result = self.execute("图表和字幕分别提供什么信息？", respond)
        self.assertEqual(result["answer"]["excerpts"][0]["text"], "产量：10%")
        report = result["collaboration"]
        self.assertEqual(report["frames"][0]["frame_id"], frame["frame_id"])
        self.assertEqual(report["frames"][0]["text"], frame["text"])
        self.assertEqual(report["follow_up_rounds"], 0)
        self.assertEqual(report["conflicts"], [])

    def test_planned_rewrites_query_and_respects_follow_up_false(self):
        calls = []

        def respond(request):
            path = request.url.path.rsplit("/", 1)[-1]
            body = json.loads(request.content)
            if path == "plan":
                return httpx.Response(200, json={
                    "use_visual": True, "rewrite_query": "产量 10% 图表", "follow_up": False,
                })
            calls.append(path)
            if path == "search-transcript":
                self.assertEqual(body["query"], "产量 10% 图表")
                return httpx.Response(200, json=self.transcripts)
            return httpx.Response(200, json={"items": [self.frame]})

        result = self.execute("比较 0:01 的画面和字幕", respond, revision=EVAL_PLANNED_REVISION)
        self.assertCountEqual(calls, ["search-transcript", "frame-observations"])
        self.assertEqual(result["collaboration"]["follow_up_rounds"], 0)
        self.assertEqual(len(result["collaboration"]["conflicts"]), 1)

    def test_planned_visual_decision_overrides_rule(self):
        def respond(request):
            path = request.url.path.rsplit("/", 1)[-1]
            if path == "plan":
                return httpx.Response(200, json={"use_visual": False, "rewrite_query": None, "follow_up": False})
            self.assertEqual(path, "search-transcript")
            return httpx.Response(200, json=self.transcripts)

        result = self.execute("比较 0:01 的画面和字幕", respond, revision=EVAL_PLANNED_REVISION)
        self.assertEqual(result["collaboration"]["frames"], [])
        self.assertEqual([role["role"] for role in result["collaboration"]["roles"]], ["coordinator", "research", "organizer"])

    def test_planned_visual_true_on_question_without_visual_keyword(self):
        def respond(request):
            path = request.url.path.rsplit("/", 1)[-1]
            if path == "plan":
                return httpx.Response(200, json={"use_visual": True, "rewrite_query": None, "follow_up": False})
            if path == "search-transcript":
                return httpx.Response(200, json=self.transcripts)
            return httpx.Response(200, json={"items": [self.frame]})

        result = self.execute("产量是多少？", respond, revision=EVAL_PLANNED_REVISION)
        self.assertEqual(len(result["collaboration"]["frames"]), 1)

    def test_planned_follow_up_true_refetches_once_on_conflict(self):
        calls = []

        def respond(request):
            path = request.url.path.rsplit("/", 1)[-1]
            body = json.loads(request.content)
            if path == "plan":
                return httpx.Response(200, json={"use_visual": True, "rewrite_query": None, "follow_up": True})
            if path == "search-transcript":
                return httpx.Response(200, json=self.transcripts)
            calls.append(body["step_key"])
            if body["step_key"] == "visual:conflict-follow-up":
                self.assertEqual(body["exclude_frame_id"], self.frame["frame_id"])
                return httpx.Response(200, json={"items": []})
            return httpx.Response(200, json={"items": [self.frame]})

        result = self.execute("比较 0:01 的画面和字幕", respond, revision=EVAL_PLANNED_REVISION)
        self.assertEqual(calls, ["visual:frames", "visual:conflict-follow-up"])
        self.assertEqual(result["collaboration"]["follow_up_rounds"], 1)

    def test_rejects_roles_tools_and_dependency_cycles(self):
        for plan in (
            (RoleTask("visual", "search-transcript"),),
            (RoleTask("research", "search-transcript", ("unknown",)),),
            (RoleTask("research", "search-transcript", ("visual",)), RoleTask("visual", "frame-observations", ("research",))),
        ):
            with self.subTest(plan=plan), self.assertRaises(ValueError):
                execution_batches(plan)
