import MarkdownIt from "markdown-it";
import TurndownService from "turndown";
import {gfm} from "turndown-plugin-gfm";
import type {ChatRun} from "./chat.js";

export type NoteDraft = {
  id: string; version_id: string; title: string; body_markdown: string; revision: number;
  chapters: {id: string; title: string; body_markdown: string}[];
  evidence: {id: string; start_ms?: number; timestamp_us?: number}[];
  answers: {run_id: string; question: string; answer: NonNullable<ChatRun["result"]> & {evidence: ChatRun["evidence"]}}[];
};

export type NoteProposal = {
  id: string; base_revision: number; chapter_id: string; status: string; error_code?: string;
  original_markdown: string; replacement_markdown: string;
};

const chapterMarker = /^<!-- note-chapter:([0-9a-f-]{36}) -->\n/gm;
const renderer = new MarkdownIt({html: false});
const converter = new TurndownService({headingStyle: "atx", codeBlockStyle: "fenced", bulletListMarker: "-"});
converter.use(gfm);

// Keep image URLs in the saved Markdown without fetching images from the editable document.
renderer.renderer.rules.image = (tokens, index, options, _environment, render) => {
  const token = tokens[index];
  const label = render.renderInlineAsText(token.children ?? [], options, {});
  const src = String(token.attrGet("src") ?? "");
  return `<span data-note-image="${renderer.utils.escapeHtml(src)}" data-note-alt="${renderer.utils.escapeHtml(label)}">${renderer.utils.escapeHtml(label || "图片")}</span>`;
};
converter.addRule("noteImage", {
  filter: node => node.hasAttribute("data-note-image"),
  replacement: (_content, node) => {
    const alt = (node.getAttribute("data-note-alt") ?? "").replace(/[\\[\]]/g, "\\$&");
    return `![${alt}](<${node.getAttribute("data-note-image")}>)`;
  },
});

export function renderNoteMarkdown(markdown: string): string {
  return renderer.render(markdown);
}

// Chapter anchors belong to the stored document, so the editing surface keeps them as data.
export function loadNoteDocument(surface: HTMLElement, body: string): ReadonlyMap<string, string> {
  const markers = [...body.matchAll(chapterMarker)];
  const originals = new Map([["", body.slice(0, markers[0]?.index ?? body.length)]]);
  for (const [index, marker] of markers.entries()) {
    originals.set(marker[1], body.slice(marker.index + marker[0].length, markers[index + 1]?.index ?? body.length));
  }
  const nodes = [...originals].filter(([id, markdown]) => id || markdown).map(([id, markdown]) => {
    const section = surface.ownerDocument.createElement("section");
    section.dataset.noteChapter = id;
    section.innerHTML = renderNoteMarkdown(markdown) || "<p><br></p>";
    return section;
  });
  surface.replaceChildren(...nodes);
  return originals;
}

export function readNoteDocument(surface: HTMLElement, originals: ReadonlyMap<string, string>): Map<string, string> {
  const document = surface.ownerDocument;
  const regions = new Map([...originals.keys()].map(id => [id, document.createElement("div")]));
  const firstChapter = [...originals.keys()].find(Boolean) ?? "";
  let current = surface.querySelector("[data-note-chapter]") ? "" : firstChapter;
  for (const node of surface.childNodes) {
    const id = node.nodeType === 1 ? (node as HTMLElement).dataset.noteChapter : undefined;
    if (id !== undefined && regions.has(id)) {
      current = id;
      for (const child of node.childNodes) regions.get(current)?.append(child.cloneNode(true));
    } else {
      regions.get(current)?.append(node.cloneNode(true));
    }
  }
  return new Map([...regions].map(([id, region]) => [id, converter.turndown(region)]));
}

export function saveNoteDocument(body: string, originals: ReadonlyMap<string, string>, rendered: ReadonlyMap<string, string>,
  edited: ReadonlyMap<string, string>): string {
  const changes = new Map<string, string>();
  for (const [id, markdown] of edited) {
    if (markdown !== rendered.get(id)) changes.set(id, markdown ? markdown + "\n\n" : "");
  }
  const prefix = originals.get("") ?? "";
  const chapters = replaceDraftChapters(body.slice(prefix.length), changes);
  return (changes.get("") ?? prefix) + chapters;
}

export function plainNoteMarkdown(title: string, body: string): string {
  return "# " + title.trim().replace(/\s*\n\s*/g, " ") + "\n\n" + body.replace(chapterMarker, "");
}

export function replaceDraftChapters(body: string, drafts: ReadonlyMap<string, string>): string {
  const markers = [...body.matchAll(chapterMarker)];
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

export function noteRewriteSelection(markdown: string, selected: string) {
  const text = selected.trim();
  if (!text) return;
  const escaped = text.replace(/[\\`*_{}\[\]<>()#+\-.!|>~]/g, "\\$&");
  for (const candidate of new Set([text, escaped])) {
    const start = markdown.indexOf(candidate);
    if (start >= 0 && markdown.lastIndexOf(candidate) === start) {
      return noteSelection(markdown, start, start + candidate.length);
    }
  }
}
