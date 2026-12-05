const transcriptReasons: Record<string, string> = {
  asr_not_configured: "导入时未配置语音转写服务，视频也没有可提取的内嵌字幕",
  no_audio_track: "视频没有音轨，也没有可提取的内嵌字幕",
  no_speech: "音轨中未识别到有效语音",
  no_subtitle: "未找到可提取的字幕",
  ASR_TRANSCRIPTION_FAILED: "语音转写服务未能完成识别",
  ASR_AUDIO_EXTRACTION_FAILED: "原视频的音轨提取失败",
};

export type TranscriptState = {status: string; reason?: string; dependency_reason?: string};

export function transcriptReason(reason: string): string | undefined {
  return transcriptReasons[reason];
}

export function canImportTranscript(state: TranscriptState): boolean {
  return (state.status === "unavailable" || state.status === "failed") &&
    Boolean(state.reason && transcriptReason(state.reason));
}
