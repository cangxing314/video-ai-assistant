import assert from "node:assert/strict";
import test from "node:test";
import {readEvents, seekTime, timeLabel} from "../dist/protocol.js";

test("progress parsing preserves replay IDs and handles split UTF-8 and heartbeats", async () => {
  const bytes = new TextEncoder().encode(
    "id: version:4\r\nevent: progress.ready\r\ndata: {}\r\n\r\n" +
    ": heartbeat\n\n" +
    "id: version:5\nevent: task.changed\ndata: {\"title\":\"章节\"}\n\n" +
    "event: progress.reset\ndata: {}\n\n" +
    "id: version:6\nevent: task.changed\ndata: incomplete",
  );
  const source = new ReadableStream({
    start(controller) {
      for (let index = 0; index < bytes.length; index += 2) controller.enqueue(bytes.slice(index, index + 2));
      controller.close();
    },
  });
  const frames = [];
  for await (const frame of readEvents(source)) frames.push(frame);
  assert.deepEqual(frames, [
    {id: "version:4", event: "progress.ready", data: "{}"},
    {id: "version:5", event: "task.changed", data: '{"title":"章节"}'},
    {id: undefined, event: "progress.reset", data: "{}"},
  ]);
});

test("player positions preserve subsecond source timestamps", () => {
  assert.equal(seekTime(1250, 10), 1.25);
  assert.equal(seekTime(10050, 10), 10);
  assert.equal(seekTime(3750, NaN), 3.75);
  assert.equal(timeLabel(1250), "00:01");
  assert.equal(timeLabel(3701125), "1:01:41");
});
