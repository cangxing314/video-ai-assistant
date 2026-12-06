import assert from "node:assert/strict";
import test from "node:test";
import {canRequestQAIndex, chatActive, chatSections} from "../dist/chat.js";

test("chat separates video, model and web evidence", () => {
  const run = {
    evidence: [{evidence_id: "cue", video_id: "video", start_ms: 1220}],
    result: {
      answer: {excerpts: [{evidence_id: "cue", source_type: "source_grounded", text: "原字幕"}]},
      collaboration: {frames: [{video_id: "video", timestamp_us: 999000, text: "原帧观察"}]},
      additions: {
        supplement_status: "completed", supplementary_explanation: "通用解释",
        web_grounded: [
          {title: "网页", url: "https://example.org/fixture", excerpt: "网页片段"},
          {title: "无效链接", url: "file:///fixture.txt", excerpt: "降级为纯文本"},
        ],
      },
    },
  };
  const sections = chatSections(run, "video");
  assert.deepEqual(sections.map(section => section.label), ["原视频依据", "模型补充", "网页依据"]);
  assert.deepEqual(sections.map(section => section.kind), ["evidence", "model", "web"]);
  assert.deepEqual(sections[0].quotes.map(quote => quote.time), [1220, 999]);
  assert.equal(sections[1].quotes[0].text, "通用解释");
  assert.equal(sections[2].quotes[0].url, "https://example.org/fixture");
  assert.equal(sections[2].quotes[1].url, undefined);
  assert.deepEqual(chatSections({result: null}, "video"), []);
});

test("polling stops at terminal statuses", () => {
  assert.equal(chatActive("queued"), true);
  assert.equal(chatActive("running"), true);
  assert.equal(chatActive("cancelled"), false);
  assert.equal(chatActive("partially_succeeded"), false);
});

test("grounded answer appears first with timestamp and web references", () => {
  const run = {
    evidence: [{evidence_id: "cue", video_id: "video", start_ms: 1220}],
    result: {additions: {
      supplement_status: "completed", supplementary_explanation: "有依据的回答",
      answer_sources: [{kind: "transcript", id: "cue"}, {kind: "web", id: "page"}],
      web_grounded: [{source_id: "page", title: "参考资料", url: "https://example.org/page", excerpt: "网页片段"}],
    }},
  };
  const sections = chatSections(run, "video");
  assert.equal(sections[0].label, "基于资料的回答");
  assert.equal(sections[0].quotes[0].text, "有依据的回答");
  assert.equal(sections[0].quotes[1].time, 1220);
  assert.equal(sections[0].quotes[2].url, "https://example.org/page");
});

test("existing planned index can be started from the workspace", () => {
  assert.equal(canRequestQAIndex("available", {status: "planned"}), true);
  assert.equal(canRequestQAIndex("available", {status: "not_selected"}), true);
  assert.equal(canRequestQAIndex("available", {status: "failed", reason: "INDEX_CONFIGURATION_CHANGED"}), true);
  assert.equal(canRequestQAIndex("available", {status: "queued"}), false);
  assert.equal(canRequestQAIndex("available", {status: "available"}), false);
  assert.equal(canRequestQAIndex("pending", {status: "planned"}), false);
});

test("chat keeps each claim beside its citation and displays explicit refusal", () => {
  const first = {kind: "transcript", id: "first"};
  const second = {kind: "transcript", id: "second"};
  const run = {
    evidence: [{evidence_id: "first", video_id: "video", start_ms: 500},
      {evidence_id: "second", video_id: "video", start_ms: 3000}],
    result: {additions: {
      supplement_status: "completed", supplementary_explanation: "ARM64\nAPK",
      answer_sources: [first, second],
      claims: [{text: "ARM64", sources: [first]}, {text: "APK", sources: [second]}],
    }},
  };
  assert.deepEqual(chatSections(run, "video")[0].quotes.map(item => item.time ?? item.text),
    ["ARM64", 500, "APK", 3000]);
  run.result.additions = {supplement_status: "insufficient_evidence"};
  assert.equal(chatSections(run, "video")[0].label, "证据不足");
});
