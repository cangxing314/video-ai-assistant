import assert from "node:assert/strict";
import test from "node:test";
import {canImportTranscript, transcriptReason} from "../dist/transcript.js";

test("offer subtitle import when the transcript is missing or transcription failed", () => {
  for (const reason of ["asr_not_configured", "no_subtitle", "no_audio_track", "no_speech"]) {
    assert.ok(canImportTranscript({status: "unavailable", reason}));
    assert.ok(transcriptReason(reason));
  }
  assert.match(transcriptReason("asr_not_configured"), /导入时未配置语音转写服务/);
  assert.ok(canImportTranscript({status: "failed", reason: "ASR_TRANSCRIPTION_FAILED"}));
  for (const status of ["available", "queued", "running", "waiting"]) {
    assert.equal(canImportTranscript({status, reason: "no_subtitle"}), false);
  }
  assert.equal(canImportTranscript({status: "failed", reason: "INVALID_MEDIA"}), false);
});
