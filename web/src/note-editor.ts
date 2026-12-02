import type {ChatRun} from "./chat.js";

export type NoteDraft = {
  id: string; version_id: string; title: string; body_markdown: string; revision: number;
  chapters: {id: string; title: string; body_markdown: string}[];
  answers: {run_id: string; question: string; answer: NonNullable<ChatRun["result"]> & {evidence: ChatRun["evidence"]}}[];
};

export type NoteProposal = {
  id: string; base_revision: number; chapter_id: string; status: string; error_code?: string;
  original_markdown: string; replacement_markdown: string;
};

export function replaceDraftChapters(body: string, drafts: ReadonlyMap<string, string>): string {
  const markers = [...body.matchAll(/^<!-- note-chapter:([0-9a-f-]{36}) -->\n/gm)];
  let composed = body.slice(0, markers[0]?.index ?? body.length);
  markers.forEach((marker, i) => {
    const next = markers[i + 1]?.index ?? body.length;
    const before = body.slice(marker.index + marker[0].length, next);
    let text = drafts.get(marker[1]) ?? before;
    if (i + 1 < markers.length && text !== "" && !text.endsWith("\n")) text += "\n";
    composed += marker[0] + text;
  });
  return composed;
}

export function noteSelection(value: string, start: number, end: number): {start_offset: number; end_offset: number} | undefined {
  if (start < 0 || end <= start || end > value.length || !value.slice(start, end).trim()) return;
  const left = Array.from(value.slice(0, start)).length;
  const right = Array.from(value.slice(0, end)).length;
  if (right - left <= 8000) return {start_offset: left, end_offset: right};
}
