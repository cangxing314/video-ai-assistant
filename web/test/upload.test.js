import assert from "node:assert/strict";
import {createHash} from "node:crypto";
import test from "node:test";
import {fileSHA256} from "../dist/upload.js";
import {requestKey} from "../dist/protocol.js";

test("hashes a large upload by slice without buffering the full file", async () => {
  const payload = Buffer.alloc(9 * 1024 * 1024 + 37, 253);
  payload[payload.length - 1] = 71;
  const file = new Blob([payload]);
  file.arrayBuffer = () => assert.fail("must not read the entire file at once");
  const updates = [];
  const hash = await fileSHA256(file, new AbortController().signal, size => updates.push(size));
  assert.equal(hash, createHash("sha256").update(payload).digest("hex"));
  assert.deepEqual(updates, [4 * 1024 * 1024, 8 * 1024 * 1024, payload.length]);
});

test("stops reading when upload is cancelled", async () => {
  const controller = new AbortController();
  const blob = new Blob([new Uint8Array(5 * 1024 * 1024)]);
  await assert.rejects(fileSHA256(blob, controller.signal, () => controller.abort()), {name: "AbortError"});
});

test("request keys only require crypto.getRandomValues", () => {
  assert.match(requestKey(), /^[a-f0-9]{32}$/);
  assert.notEqual(requestKey(), requestKey());
});
