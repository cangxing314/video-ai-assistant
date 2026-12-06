from http.server import BaseHTTPRequestHandler, ThreadingHTTPServer
from pathlib import Path
import threading
import unittest
from unittest.mock import Mock

from local_baseline import (
    BaselineError, EMBEDDING_MODEL, FACT, LocalHTTP, OLLAMA, TEXT_MODEL,
    baseline_env, local_model, local_ports, source_for_answer,
)


class LocalBaselineTest(unittest.TestCase):
    def test_environment_is_fresh_and_keeps_provider_urls_local(self):
        parent = {
            "PATH": "/tools", "HTTPS_PROXY": "http://proxy.example", "DOCKER_HOST": "tcp://remote",
            "TEXT_MODEL_BASE_URL": "https://model.example", "TEXT_MODEL_API_KEY": "previous-key",
            "EMBEDDING_KEY_FILE": "previous-key-file", "BRAVE_SEARCH_API_KEY": "previous-search-key",
            "ASR_MODEL_BASE_URL": "https://audio.example", "VISION_MODEL_NAME": "cloud-vision",
            "MYSQL_DATABASE": "existing_data", "COMPOSE_FILE": "other-environment.yaml",
        }
        ports = local_ports()
        env = baseline_env(parent, ports, Path("baseline/assets"))
        self.assertEqual(len(set(ports.values())), len(ports))
        self.assertEqual(env["PATH"], parent["PATH"])
        self.assertFalse({"HTTPS_PROXY", "DOCKER_HOST", "COMPOSE_FILE"} & env.keys())
        self.assertEqual(env["TEXT_MODEL_BASE_URL"], OLLAMA + "/v1")
        self.assertEqual(env["EMBEDDING_BASE_URL"], OLLAMA + "/v1")
        self.assertEqual(env["EMBEDDING_MODEL_NAME"], EMBEDDING_MODEL)
        self.assertEqual(env["MYSQL_DATABASE"], "video_baseline")
        self.assertEqual(env["QA_INDEX_SYNTHETIC"], "false")
        for key in ("TEXT_MODEL_API_KEY", "EMBEDDING_KEY_FILE", "BRAVE_SEARCH_API_KEY",
                    "ASR_MODEL_BASE_URL", "VISION_MODEL_NAME"):
            self.assertEqual(env[key], "")

    def test_signed_url_must_stay_on_the_same_local_service(self):
        client = LocalHTTP("http://127.0.0.1:12345")
        self.assertEqual(client.url("/api/upload?grant=token"),
                         "http://127.0.0.1:12345/api/upload?grant=token")
        for url in ("//cloud.example/file", "http://127.0.0.1:12346/file",
                    "https://127.0.0.1:12345/file", "http://user@127.0.0.1:12345/file"):
            with self.subTest(url=url), self.assertRaises(BaselineError):
                client.url(url)

    def test_redirect_does_not_get_followed(self):
        class Handler(BaseHTTPRequestHandler):
            def do_GET(self):
                self.server.paths.append(self.path)
                self.send_response(302)
                self.send_header("Location", "https://cloud.example/file")
                self.end_headers()

            def log_message(self, *args):
                pass

        with ThreadingHTTPServer(("127.0.0.1", 0), Handler) as server:
            server.paths = []
            thread = threading.Thread(target=server.serve_forever)
            thread.start()
            try:
                client = LocalHTTP(f"http://127.0.0.1:{server.server_port}")
                with self.assertRaisesRegex(BaselineError, "HTTP 302"):
                    client.call("GET", "/redirect")
                self.assertEqual(server.paths, ["/redirect"])
            finally:
                server.shutdown()
                thread.join()

    def test_model_must_have_local_weights(self):
        client = Mock()
        model = {"name": TEXT_MODEL, "digest": "a" * 64, "size": 100}
        client.call.return_value = {}
        self.assertEqual(local_model(client, [model], TEXT_MODEL)["sha256"], "a" * 64)
        client.call.return_value = {"remote_host": "https://cloud.example"}
        with self.assertRaisesRegex(BaselineError, "remote service"):
            local_model(client, [model], TEXT_MODEL)
        with self.assertRaisesRegex(BaselineError, "no local weights"):
            local_model(client, [dict(model, size=0)], TEXT_MODEL)

    def test_model_source_must_resolve_to_original_caption(self):
        citation = {"evidence_id": "cue", "video_id": "video", "version_id": "version",
                    "start_ms": 500, "evidence_url": "/evidence/cue"}
        run = {"status": "succeeded", "web_enabled": False, "result": {
            "additions": {"supplement_status": "completed", "supplementary_explanation": "Cobalt blue",
                          "answer_sources": [{"kind": "transcript", "id": "cue"}]},
            "evidence": [citation],
        }}
        api = Mock()
        api.call.return_value = dict(citation, end_ms=1500, text=FACT)
        self.assertEqual(source_for_answer(api, run, "video", "version")["start_ms"], 500)
        api.call.assert_called_once_with("GET", "/evidence/cue")
        api.call.return_value["start_ms"] = 2500
        with self.assertRaisesRegex(BaselineError, "original caption"):
            source_for_answer(api, run, "video", "version")
        run["result"]["additions"]["answer_sources"][0]["id"] = "another-cue"
        with self.assertRaisesRegex(BaselineError, "expected transcript timestamp"):
            source_for_answer(api, run, "video", "version")
        run["web_enabled"] = True
        with self.assertRaisesRegex(BaselineError, "must stay disabled"):
            source_for_answer(api, run, "video", "version")


if __name__ == "__main__":
    unittest.main()
