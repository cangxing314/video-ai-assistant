import {test} from "node:test";
import assert from "node:assert/strict";
import {evidenceLocation, workspaceLink} from "../dist/collection-workspace.js";

const video = "11111111-1111-1111-1111-111111111111";
const version = "22222222-2222-2222-2222-222222222222";
const collection = "33333333-3333-3333-3333-333333333333";

test("a citation keeps its precise time and version when opened from a collection", () => {
  const base = new URL("https://video.example/?collection=" + collection);
  const citation = workspaceLink(base, video, version, 875);
  assert.deepEqual(evidenceLocation(citation), {video, version, milliseconds: 875});
  assert.equal(citation.searchParams.get("collection"), collection);
  const workspace = workspaceLink(citation, video);
  assert.equal(evidenceLocation(workspace), undefined);
  assert.equal(workspace.searchParams.get("collection"), collection);
  assert.equal(workspace.searchParams.get("video"), video);
});

test("pinned playback requires exact identifiers and an integer timestamp", () => {
  const citation = path => evidenceLocation(new URL("https://video.example/?" + path));
  assert.deepEqual(citation("video="+video+"&version="+version+"&t=0"), {video, version, milliseconds: 0});
  for (const t of ["", "-1", "1.5", "1e3", "9007199254740992"]) {
    assert.equal(citation("video="+video+"&version="+version+"&t="+t), undefined);
  }
  assert.equal(citation("video="+video+"&version=bad&t=1"), undefined);
});
