import {test} from "node:test";
import assert from "node:assert/strict";
import {canCancel, groupBatchTasks} from "../dist/task-center.js";

test("batch stage actions stay within the matching version", () => {
  const items = [{version_id: "version-a"}, {version_id: null}, {version_id: "version-b"}];
  const stages = [
    {id: "failed", version_id: "version-a", status: "failed"},
    {id: "succeeded", version_id: "version-b", status: "succeeded"},
    {id: "unrelated", version_id: "version-c", status: "failed"},
  ];
  const grouped = groupBatchTasks(items, stages);
  assert.deepEqual(grouped.get("version-a"), [stages[0]]);
  assert.deepEqual(grouped.get("version-b"), [stages[1]]);
  assert.equal(grouped.has("version-c"), false);
  assert.equal(grouped.has(null), false);
});

test("cancel stays available for pending and running work", () => {
  for (const status of ["awaiting_upload", "queued", "running", "retry_wait"]) assert.equal(canCancel(status), true);
  for (const status of ["succeeded", "failed", "cancel_requested", "cancelled"]) assert.equal(canCancel(status), false);
});
