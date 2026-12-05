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
