import assert from "node:assert/strict";
import {createHash} from "node:crypto";
import test from "node:test";
import {fileSHA256, videoLinkFromShare} from "../dist/upload.js";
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

test("recognizes a Bilibili share title with a missing scheme slash and retains the page", () => {
  assert.deepEqual(videoLinkFromShare("【课程介绍】https:/www.bilibili.com/video/BV1SVkHzwEPF?p=2&share=demo。"), {
    url: "https://www.bilibili.com/video/BV1SVkHzwEPF?p=2&share=demo",
  });
});

test("accepts clean links and extracts a YouTube URL from share text", () => {
  for (const input of ["https://youtu.be/abcdefghijk", "查看 (youtu.be/abcdefghijk)。"]) {
    assert.deepEqual(videoLinkFromShare(input), {url: "https://youtu.be/abcdefghijk"});
  }
  assert.deepEqual(videoLinkFromShare("https://www.youtube.com/watch?v=abcdefghijk#share"),
    {url: "https://www.youtube.com/watch?v=abcdefghijk"});
});

test("distinguishes empty, unsupported and ambiguous share text", () => {
  assert.match(videoLinkFromShare("  ").error, /请粘贴/);
  for (const input of ["https://bilibili.com.example.org/video/123", "https://user@youtu.be/abcdefghijk", "无视频链接"]) {
    assert.match(videoLinkFromShare(input).error, /没有识别到/);
  }
  assert.match(videoLinkFromShare("https://youtu.be/abcdefghijk https://youtu.be/01234567890").error, /多个/);
});
