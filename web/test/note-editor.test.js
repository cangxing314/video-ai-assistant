import assert from "node:assert/strict";
import test from "node:test";
import {parseHTML} from "linkedom";
import {loadNoteDocument, noteRewriteSelection, noteSelection, plainNoteMarkdown, readNoteDocument,
  renderNoteMarkdown, replaceDraftChapters, saveNoteDocument} from "../dist/note-editor.js";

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

const first = "a1234567-1234-4567-8123-123456789012";
const second = "b1234567-1234-4567-8123-123456789012";
const marker = id => `<!-- note-chapter:${id} -->\n`;
const source = "视频概览\n\n" + marker(first) + "## 一\n\n- [原字幕](/evidence/1) 新知识\\.\n\n" +
  marker(second) + "## 二\n\n原始文字与 **重点**\n";

test("one editable document renders rich Markdown and saves changes to both chapters", () => {
  const {document} = parseHTML("<div></div>");
  const surface = document.querySelector("div");
  const originals = loadNoteDocument(surface, source);
  const initial = readNoteDocument(surface, originals);
  assert.equal(saveNoteDocument(source, originals, initial, initial), source);
  assert.equal(surface.querySelector("a").getAttribute("href"), "/evidence/1");
  assert.equal(surface.querySelector("strong").textContent, "重点");
  const chapters = surface.querySelectorAll("[data-note-chapter]");
  chapters[1].querySelector("h2").textContent = "改写一";
  chapters[2].querySelector("strong").textContent = "新重点";
  const saved = saveNoteDocument(source, originals, initial, readNoteDocument(surface, originals));
  assert.match(saved, /视频概览/);
  assert.match(saved, /## 改写一/);
  assert.match(saved, /\*\*新重点\*\*/);
  assert.match(saved, /\[原字幕\]\(\/evidence\/1\)/);
  assert.ok(saved.indexOf(marker(first)) < saved.indexOf(marker(second)));
  assert.ok(!plainNoteMarkdown("课程笔记", saved).includes("note-chapter"));
});

test("a full selection replacement preserves the saved chapter identifiers", () => {
  const {document} = parseHTML("<div></div>");
  const surface = document.querySelector("div");
  const originals = loadNoteDocument(surface, source);
  const initial = readNoteDocument(surface, originals);
  surface.textContent = "一份新的全文";
  assert.equal(saveNoteDocument(source, originals, initial, readNoteDocument(surface, originals)),
    marker(first) + "一份新的全文\n\n" + marker(second));
});

test("editor omits active HTML, script URLs and remote image loading", () => {
  const html = renderNoteMarkdown('<img src="x" onerror="alert(1)">\n\n[坏链接](javascript:alert(1))\n\n![图示](https://example.test/diagram.png)');
  assert.doesNotMatch(html, /<img[^>]+>|href="javascript:/i);
  assert.match(html, /data-note-image="https:\/\/example\.test\/diagram\.png"/);
});

test("finds rewrite offsets in escaped Unicode Markdown only when unambiguous", () => {
  assert.deepEqual(noteRewriteSelection("😀 开头。句号\\.", "句号."), {start_offset: 5, end_offset: 9});
  assert.equal(noteRewriteSelection("重复与重复", "重复"), undefined);
});
