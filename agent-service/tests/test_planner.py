import json
import unittest
from types import SimpleNamespace

import httpx

from app.planner import Planner, parse_plan


class ParsePlanTests(unittest.TestCase):
    def test_accepts_valid_plan(self):
        plan = parse_plan('{"use_visual": true, "rewrite_query": null, "follow_up": false}', visual_enabled=True)
        self.assertTrue(plan.use_visual)
        self.assertIsNone(plan.rewrite_query)
        self.assertFalse(plan.follow_up)

    def test_trims_rewrite_and_forces_visual_off(self):
        plan = parse_plan('{"use_visual": true, "rewrite_query": "  BST rule  ", "follow_up": true}', visual_enabled=False)
        self.assertFalse(plan.use_visual)
        self.assertEqual(plan.rewrite_query, "BST rule")
        self.assertTrue(plan.follow_up)

    def test_rejects_non_boolean_fields(self):
        self.assertIsNone(parse_plan('{"use_visual": "yes", "rewrite_query": null, "follow_up": false}', visual_enabled=True))
        self.assertIsNone(parse_plan('{"use_visual": true, "rewrite_query": null, "follow_up": 1}', visual_enabled=True))

    def test_rejects_garbage(self):
        self.assertIsNone(parse_plan("no json here", visual_enabled=True))


class PlannerTests(unittest.IsolatedAsyncioTestCase):
    async def test_decide_reads_json_from_model(self):
        def handler(request: httpx.Request) -> httpx.Response:
            body = json.loads(request.content)
            self.assertEqual(body["reasoning_effort"], "none")
            return httpx.Response(200, json={"choices": [{"message": {"content":
                '{"use_visual": true, "rewrite_query": null, "follow_up": false}'}}]})

        planner = Planner("http://planner/v1", "qwen3.5:4b", transport=httpx.MockTransport(handler))
        plan = await planner.decide(SimpleNamespace(question="What is the left child of 50?", visual_enabled=True))
        self.assertTrue(plan.use_visual)

    async def test_decide_returns_none_on_bad_response(self):
        def handler(_request: httpx.Request) -> httpx.Response:
            return httpx.Response(500, text="down")

        planner = Planner("http://planner/v1", "qwen3.5:4b", transport=httpx.MockTransport(handler))
        self.assertIsNone(await planner.decide(SimpleNamespace(question="q", visual_enabled=True)))


if __name__ == "__main__":
    unittest.main()
