import json
from pathlib import Path
from tempfile import TemporaryDirectory
import unittest
from unittest.mock import patch

from course_metrics import review_metrics, review_template, transcription_metrics
from local_baseline import BaselineError
from local_course_evaluation import load_cases, load_dataset, measure_answer_context, retrieval_summary, search_case, search_scores


def interval(start, end):
    return {"start_ms": start, "end_ms": end}


def example_case(key, alias, split):
    return {"case_id": key, "category": "qa", "split": split, "provenance": "human_verified",
            "input": {"asset_ref": alias, "instruction": "Which key opens the door?"},
            "expected": {"rubric": "The answer is cobalt.", "reference_ranges": [interval(200, 300)]}}


class CourseEvaluationTest(unittest.TestCase):
    def test_retrieval_counts_distinct_ranges_and_uses_first_relevant_rank(self):
        ranges = [interval(10, 20), interval(30, 40)]
        score = search_scores([interval(0, 10), interval(10, 19), interval(16, 20)], ranges)
        self.assertEqual(score["recall_at_1"], 0)
        self.assertEqual(score["recall_at_3"], 0.5)
        self.assertEqual(score["hit_at_3"], 1)
        self.assertEqual(score["reciprocal_rank_at_5"], 0.5)
        self.assertEqual(score["missed_ranges"], [ranges[1]])
        empty = search_scores([], ranges)
        self.assertEqual(empty["reciprocal_rank_at_5"], 0)
        summary = retrieval_summary([{"status": "error"}, {"status": "succeeded", "scores": empty}])
        self.assertEqual((summary["eligible"], summary["measured"], summary["recall_at_5"]), (2, 1, 0))
        self.assertIsNone(retrieval_summary([])["recall_at_5"])

    def test_a_course_cannot_enter_both_splits_using_different_aliases(self):
        with TemporaryDirectory() as folder:
            path = Path(folder) / "cases.jsonl"
            first, second = example_case("a", "one", "development"), example_case("b", "two", "holdout")
            path.write_text("\n".join(map(json.dumps, (first, second))), encoding="utf-8")
            assets = {alias: {"sha256": "same", "duration_ms": 500} for alias in ("one", "two")}
            with self.assertRaisesRegex(BaselineError, "other split"):
                load_cases(path, assets, "human_verified")
            assets["two"]["sha256"] = "another"
            self.assertEqual(len(load_cases(path, assets, "human_verified")), 2)
            assets["one"]["duration_ms"] = 250
            with self.assertRaisesRegex(BaselineError, "invalid time range"):
                load_cases(path, assets, "human_verified")

    def test_manifest_requires_a_local_file_and_permission(self):
        with TemporaryDirectory() as folder:
            root = Path(folder)
            (root / "a.srt").write_text("fixture", encoding="utf-8")
            (root / "cases.jsonl").write_text(json.dumps(example_case("a", "one", "development")),
                                               encoding="utf-8")
            manifest = root / "manifest.json"
            row = {"path": "a.srt", "duration_ms": 500, "source": "course-1",
                   "permission": {"basis": "Owner granted local use", "local_evaluation": False}}
            data = {"version": 1, "cases": "cases.jsonl", "assets": {"one": row}}

            def read():
                manifest.write_text(json.dumps(data), encoding="utf-8")
                return load_dataset(manifest)

            with self.assertRaisesRegex(BaselineError, "authorization"):
                read()
            row["permission"]["local_evaluation"] = True
            self.assertEqual(read()[2], "human_verified")
            data["provenance"] = "transcript_derived"
            with self.assertRaisesRegex(BaselineError, "Invalid provenance"):
                read()
            item = example_case("a", "one", "development")
            item["provenance"] = "transcript_derived"
            (root / "cases.jsonl").write_text(json.dumps(item), encoding="utf-8")
            self.assertEqual(read()[2], "transcript_derived")
            row["path"] = "https://example.org/a.srt"
            with self.assertRaisesRegex(BaselineError, "local file"):
                read()

    def test_synthetic_pilot_never_reports_human_verified_provenance(self):
        assets, cases, provenance = load_dataset(None)
        self.assertEqual(provenance, "synthetic_fixture")
        self.assertEqual({case["provenance"] for case in cases}, {"synthetic_fixture"})
        self.assertEqual(len(assets), 3)
        self.assertEqual(len(cases), 9)

    def test_answer_context_coverage_does_not_rewrite_ranked_results(self):
        case = example_case("a", "one", "development")
        hits = [interval(100, 200)]
        original = search_scores(hits, case["expected"]["reference_ranges"])
        row = {"case": case, "ranked_retrieval": {"scores": original},
               "output": {"evidence": hits, "additions": {"transcript_context": [interval(200, 249)]}}}
        measured = measure_answer_context(row)
        self.assertEqual(measured, {"cue_count": 2, "adjacent_cue_count": 1, "reference_coverage": 1})
        self.assertEqual(original["recall_at_5"], 0)

    def test_ranked_evaluation_uses_the_same_search_mode_as_the_agent(self):
        case = example_case("a", "one", "development")
        result = {"version_id": "v1", "build_id": "b1", "revision": 1, "hits": []}
        with patch("local_course_evaluation.run_command", return_value=json.dumps(result)) as run:
            for enabled in (False, True):
                env = {"TRANSCRIPT_HYBRID_SEARCH": str(enabled).lower(), "MILVUS_PORT": "19530"}
                report = search_case(case, {"version_id": "v1"}, "owner", env, "dev.env", "index-preview")
                self.assertEqual(report["publication"]["build_id"], "b1")
                self.assertEqual("-hybrid" in run.call_args.args[0], enabled)


class CourseMetricsTest(unittest.TestCase):
    def test_transcription_cer_and_term_rate_have_explicit_denominators(self):
        with TemporaryDirectory() as folder:
            root = Path(folder)
            (root / "reference.txt").write_text("并发队列， Ｇｏ。", encoding="utf-8")
            (root / "hypothesis.txt").write_text("并发队例 go", encoding="utf-8")
            result = transcription_metrics([{"sample_id": "1", "reference": "reference.txt",
                                             "hypothesis": "hypothesis.txt", "terms": ["队列", "Go"],
                                             "duration_ms": 1000, "elapsed_ms": 500}], root)
        self.assertEqual(result["cer"], 1 / 6)
        self.assertEqual(result["term_hit_rate"], 1 / 2)
        self.assertEqual(result["samples"][0]["rtf"], 1 / 2)
        self.assertEqual(result["samples"][0]["missed_terms"], ["队列"])

    def test_review_requires_pinned_case_and_evidence(self):
        answerable = example_case("answerable", "one", "development")
        unanswerable = example_case("unanswerable", "one", "development")
        unanswerable["expected"]["must_abstain"] = True
        experiment = {"id": "test", "results": [
            {"case": answerable, "output": {"evidence": [{"evidence_id": "a"}]}},
            {"case": unanswerable, "output": {"evidence": [{"evidence_id": "b"}]}},
            {"case": example_case("timeout", "one", "development"), "output": None},
        ]}
        review = review_template(experiment)
        self.assertEqual(review_metrics(experiment, review)["reviewed"], 0)
        review["cases"][0].update(correct=False, answer_state="abstained")
        review["cases"][1].update(correct=False, answer_state="answered", claims=[
            {"text": "Cobalt", "supported": True, "evidence_ids": ["a"]},
        ])
        with self.assertRaisesRegex(BaselineError, "invalid claim"):
            review_metrics(experiment, review)
        review["cases"][1]["claims"][0].update(supported=False, evidence_ids=[])
        result = review_metrics(experiment, review)
        self.assertEqual((result["total"], result["reviewed"], result["accuracy"]), (3, 2, 0))
        self.assertEqual((result["false_refusal"], result["false_answer"], result["claim_support"]), (1, 1, 0))
        review["cases"][1].update(answer_state="no_answer", claims=[])
        result = review_metrics(experiment, review)
        self.assertEqual((result["false_answer"], result["no_answer"]), (0, 1))

    def test_review_accepts_adjacent_transcript_cues_as_sources(self):
        answerable = example_case("answerable", "one", "development")
        experiment = {"id": "test", "results": [
            {"case": answerable, "output": {
                "evidence": [{"evidence_id": "a"}],
                "additions": {"transcript_context": [{"evidence_id": "adjacent"}]},
            }},
        ]}
        review = review_template(experiment)
        review["cases"][0].update(correct=True, answer_state="answered", claims=[
            {"text": "Cobalt", "supported": True, "evidence_ids": ["adjacent"]},
        ])
        result = review_metrics(experiment, review)
        self.assertEqual((result["reviewed"], result["accuracy"], result["claim_support"]), (1, 1, 1))
        review["cases"][0]["claims"][0]["evidence_ids"] = ["missing"]
        with self.assertRaisesRegex(BaselineError, "invalid claim"):
            review_metrics(experiment, review)


if __name__ == "__main__":
    unittest.main()
