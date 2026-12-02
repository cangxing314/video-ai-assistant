import assert from "node:assert/strict";
import test from "node:test";
import {noteSelection, replaceDraftChapters} from "../dist/note-editor.js";

test("editing a chapter preserves other chapter bytes and the preface", () => {
  const first = "a1234567-1234-4567-8123-123456789012";
  const second = "b1234567-1234-4567-8123-123456789012";
  const marker = id => `<!-- note-chapter:${id} -->\n`;
  const body = "前言\n\n" + marker(first) + "第一章\n\n" + marker(second) + "保留本章 😃\n";
  assert.equal(replaceDraftChapters(body, new Map([[first, "新版第一章"]])),
    "前言\n\n" + marker(first) + "新版第一章\n" + marker(second) + "保留本章 😃\n");
  assert.equal(replaceDraftChapters(body, new Map()), body);
});

test("selection offsets count Unicode characters and reject invalid selections", () => {
  assert.deepEqual(noteSelection("😀中文结尾", 2, 4), {start_offset: 1, end_offset: 3});
  assert.equal(noteSelection("  段落", 0, 2), undefined);
  assert.equal(noteSelection("段落", 1, 3), undefined);
});
