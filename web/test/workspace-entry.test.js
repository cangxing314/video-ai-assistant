import assert from "node:assert/strict";
import {readFileSync} from "node:fs";
import test from "node:test";

const html = readFileSync(new URL("../index.html", import.meta.url), "utf8");
const tags = Array.from(html.matchAll(/<[a-z][^>]*>/gi), match => match[0]);

function byID(id) {
  const matches = tags.filter(tag => tag.includes(` id="${id}"`));
  assert.equal(matches.length, 1, id + " must identify one element");
  return matches[0];
}

test("login stays inert until JS binds and the native form submits credentials by POST", () => {
  assert.match(byID("auth-form"), /\bmethod="post"/i);
  assert.match(byID("auth-submit"), /\bdisabled\b/);
  assert.match(byID("auth-mode"), /\btype="button"/);
  assert.match(byID("auth-mode"), /\bdisabled\b/);
  for (const id of ["account", "password"]) {
    assert.ok(tags.some(tag => tag.startsWith("<label ") && tag.includes(` for="${id}"`)), id + " needs a visible label");
    assert.match(byID(id), /\baria-describedby="[^"]*\bauth-message\b[^"]*"/);
  }
  assert.match(byID("auth-message"), /\brole="status"/);
});

test("task and evaluation entry points lead to named pages with a purpose and a working import link", () => {
  for (const [link, route, page] of [
    ["tasks-nav", "tasks", "task-center"], ["evaluation-nav", "evaluation", "evaluation-page"],
  ]) {
    assert.ok(byID(link).includes(`href="/?view=${route}"`));
    for (const attribute of ["aria-labelledby", "aria-describedby"]) {
      const id = byID(page).match(new RegExp(attribute + '="([^"]+)"'))?.[1];
      assert.ok(id, page + " needs " + attribute);
      byID(id);
    }
  }
  assert.ok(tags.some(tag => tag.startsWith("<a ") && tag.includes('href="/#upload-panel"')));
  assert.match(byID("upload-panel"), /^<details\b/);
});

test("video, transcript and notes lead the study view and keep focusable section targets", () => {
  assert.match(byID("catalog-back"), /\bhref="\/"/);
  assert.match(byID("catalog-back"), /\bhidden\b/);
  assert.match(byID("upload-progress"), /^<progress\b/);
  assert.match(byID("upload-progress"), /\bhidden\b/);
  assert.match(byID("player-message"), /\brole="status"/);
  const study = html.slice(html.indexOf('class="workspace-grid study-grid"'), html.indexOf('class="workspace-grid workspace-support"'));
  for (const id of ["player", "transcript-heading", "note-heading"]) assert.ok(study.includes(`id="${id}"`));
  const nav = tags.find(tag => tag.includes('class="section-nav study-nav"'));
  assert.ok(nav, "the workspace needs in-page section navigation");
  assert.ok(study.indexOf('id="player"') < study.indexOf('id="capture-frame"'));
  assert.ok(study.indexOf('id="capture-frame"') < study.indexOf('id="transcript-heading"'));
  for (const target of ["transcript-heading", "chat-heading", "chapters-heading", "summary-heading", "note-heading"]) {
    assert.ok(html.includes(`href="#${target}"`), target + " needs a section link");
    assert.match(byID(target), /\btabindex="-1"/);
  }
});

test("local files and links share the catalog import panel", () => {
  const panel = html.match(/<details id="upload-panel"[^>]*>([\s\S]*?)<\/details>/)[1];
  for (const id of ["upload-form", "link-import-form"]) {
    assert.ok(panel.includes(`id="${id}"`));
    assert.ok(panel.includes(`aria-controls="${id}"`));
  }
  assert.match(byID("upload-note"), /^<select\b/);
  assert.match(byID("link-note-format"), /^<select\b/);
  assert.equal((panel.match(/value="text_note"/g) ?? []).length, 2);
  assert.match(byID("video-source-url"), /\btype="text"/);
  assert.match(byID("video-source-url"), /\binputmode="url"/);
});

test("desktop and narrow media views share one reading column and one note body", () => {
  const styles = readFileSync(new URL("../styles.css", import.meta.url), "utf8");
  for (const selector of [".catalog-layout", ".workspace-grid"]) {
    const definitions = styles.split(selector + " {").slice(1).map(part => part.split("}")[0]);
    assert.equal(definitions.length, 1);
    assert.match(definitions[0], /grid-template-columns: minmax\(0, 1fr\)/);
  }
  assert.ok(html.indexOf('id="upload-panel"') < html.indexOf('id="collection-workspace"'));
  assert.match(byID("draft-body"), /contenteditable="true"/);
  assert.match(byID("draft-body"), /aria-multiline="true"/);
  assert.ok(!html.includes('id="draft-chapter"'));
  assert.match(byID("select-summary"), /\btype="button"/);
});
