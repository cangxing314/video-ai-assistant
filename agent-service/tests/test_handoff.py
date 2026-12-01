import json
import os
import unittest
from unittest.mock import patch
from uuid import uuid4

from fastapi.testclient import TestClient

from app.main import create_app


class RunHandoffTests(unittest.TestCase):
    def setUp(self):
        self.token = "fixture-internal-token"
        self.client = self.enterContext(TestClient(create_app(self.token)))
        self.headers = {"Authorization": f"Bearer {self.token}"}
        self.route = "/internal/v1/runs/validate"
        run_id = str(uuid4())
        self.handoff = {
            "run_id": run_id,
            "scope_manifest_ref": run_id,
            "execution_epoch": 7,
            "graph_revision": "chat-fixture",
            "question": "这段素材讲了什么？",
            "search_limits": {"member_limit": 2, "hits_per_member": 3},
        }

    def test_reports_liveness_without_internal_credentials(self):
        reply = self.client.get("/health/live")
        self.assertEqual(reply.status_code, 200)
        self.assertEqual(reply.json(), {"status": "ok"})

    def test_validates_handoff_and_only_returns_its_execution_identity(self):
        reply = self.client.post(self.route, headers=self.headers, json=self.handoff)
        self.assertEqual(reply.status_code, 200)
        self.assertEqual(reply.headers["Cache-Control"], "no-store")
        self.assertEqual(reply.json(), {
            "run_id": self.handoff["run_id"],
            "execution_epoch": 7,
            "graph_revision": "chat-fixture",
            "status": "validated",
        })

    def test_rejects_invalid_credentials_before_body_validation(self):
        for headers in ({}, {"Authorization": "Bearer wrong"}, {"Authorization": "Basic fixture"}):
            with self.subTest(headers=headers):
                reply = self.client.post(
                    self.route,
                    headers={**headers, "Content-Type": "application/json"},
                    content="{",
                )
                self.assertEqual(reply.status_code, 401)
                self.assertEqual(reply.headers["WWW-Authenticate"], "Bearer")
                self.assertEqual(reply.headers["Cache-Control"], "no-store")

    def test_rejects_invalid_scope_budget_and_execution_identity(self):
        for changes in (
            {"run_id": "not-a-uuid"},
            {"scope_manifest_ref": str(uuid4())},
            {"execution_epoch": -1},
            {"execution_epoch": "7"},
            {"graph_revision": " "},
            {"question": " "},
            {"search_limits": {"member_limit": 0, "hits_per_member": 3}},
            {"search_limits": {"member_limit": 1, "hits_per_member": 51}},
            {"owner_id": str(uuid4())},
        ):
            with self.subTest(changes=changes):
                reply = self.client.post(self.route, headers=self.headers, json={**self.handoff, **changes})
                self.assertEqual(reply.status_code, 422)
                self.assertEqual(reply.json(), {"detail": "invalid run handoff"})
                self.assertEqual(reply.headers["Cache-Control"], "no-store")
        malformed = json.dumps(self.handoff, ensure_ascii=False)[:-1]
        reply = self.client.post(
            self.route, headers={**self.headers, "Content-Type": "application/json"}, content=malformed,
        )
        self.assertEqual(reply.json(), {"detail": "invalid run handoff"})

    def test_application_requires_configured_credentials(self):
        with patch.dict(os.environ, {"INTERNAL_SERVICE_TOKEN": "CHANGE_ME"}), self.assertRaises(RuntimeError):
            create_app()
