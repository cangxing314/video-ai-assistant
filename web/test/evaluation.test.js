import {test} from "node:test";
import assert from "node:assert/strict";
import {comparisonRows, parseEvaluationInput} from "../dist/evaluation.js";

const id = "11111111-1111-1111-1111-111111111111";

test("evaluation import retains JSONL order and validates asset alias syntax", () => {
  assert.deepEqual(parseEvaluationInput('\n{"case_id":"b"}\r\n{"case_id":"a"}\n', "sample = " + id), {
    cases: [{case_id: "b"}, {case_id: "a"}], assets: {sample: id},
  });
  assert.throws(() => parseEvaluationInput("{}\nnot json", ""), /第 2 行/);
  assert.throws(() => parseEvaluationInput("{}", "sample=" + id + "\nsample=" + id), /素材映射/);
});

test("three-route comparison aligns failures and missing results by case ID", () => {
  const entry = (key, status) => ({case: {case_id: key}, status});
  const rows = comparisonRows([
    {results: [entry("a", "succeeded"), entry("b", "timed_out")]},
    {results: [entry("b", "failed"), entry("a", "cancelled")]},
    {results: [entry("a", "failed")]},
  ]);
  assert.deepEqual(rows.map(row => [row.key, row.results.map(result => result?.status)]), [
    ["a", ["succeeded", "cancelled", "failed"]], ["b", ["timed_out", "failed", undefined]],
  ]);
});
