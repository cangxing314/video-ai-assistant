type ChatReference = {kind: "transcript" | "web"; id: string};

export type ChatRun = {
  id: string;
  status: string;
  web_enabled: boolean;
  usage: Record<string, {calls: number; tokens: number}>;
  result: {
    answer?: {message: string; excerpts: {text: string; evidence_id: string; source_type: string}[]};
    collaboration?: {frames: {text: string; timestamp_us: number; video_id: string}[]};
    additions?: {
      web_status: string;
      web_grounded?: {source_id?: string; title: string; excerpt: string; url: string}[];
      supplement_status: string;
      supplementary_explanation?: string;
      answer_sources?: ChatReference[];
      claims?: {text: string; sources: ChatReference[]}[];
    };
  } | null;
  evidence: {evidence_id?: string; start_ms?: number; video_id?: string}[];
};

export type ChatQuote = {text: string; url?: string; title?: string; time?: number};
export type ChatSection = {label: string; kind: "evidence" | "model" | "web"; quotes: ChatQuote[]};

export function chatSections(run: ChatRun, video: string): ChatSection[] {
  const result = run.result;
  if (!result) return [];
  const sections: ChatSection[] = [];
  const extra = result.additions;
  if (extra?.supplement_status === "insufficient_evidence") {
    sections.push({label: "证据不足", kind: "model", quotes: [{text: "当前资料没有提供回答这个问题所需的信息。"}]});
  }
  if (extra?.supplementary_explanation && extra.supplement_status === "completed" && extra.answer_sources?.length) {
    const claims = extra.claims ?? [{text: extra.supplementary_explanation, sources: extra.answer_sources}];
    const quotes: ChatQuote[] = [];
    for (const claim of claims) {
      quotes.push({text: claim.text});
      for (const ref of claim.sources) {
        if (ref.kind === "transcript") {
          const source = run.evidence.find(item => item.evidence_id === ref.id && item.video_id === video);
          if (source?.start_ms !== undefined) quotes.push({text: "引用字幕", time: source.start_ms});
        } else {
          const page = extra.web_grounded?.find(item => item.source_id === ref.id);
          if (page) quotes.push({text: "引用网页", title: page.title, url: safeLink(page.url)});
        }
      }
    }
    sections.push({label: "基于资料的回答", kind: "model", quotes});
  }
  const originals: ChatQuote[] = [];
  for (const cite of result.answer?.excerpts ?? []) {
    if (cite.source_type !== "source_grounded") continue;
    const source = run.evidence.find(evidence => evidence.evidence_id === cite.evidence_id && evidence.video_id === video);
    originals.push({text: cite.text, time: source?.start_ms});
  }
  for (const frame of result.collaboration?.frames ?? []) {
    originals.push({text: frame.text, time: frame.video_id === video ? Math.floor(frame.timestamp_us / 1000) : undefined});
  }
  if (originals.length) sections.push({label: "原视频依据", kind: "evidence", quotes: originals});
  if (extra?.supplementary_explanation && extra.supplement_status === "completed" && !extra.answer_sources?.length) {
    sections.push({label: "模型补充", kind: "model", quotes: [{text: extra.supplementary_explanation}]});
  }
  if (extra?.web_grounded?.length) {
    sections.push({label: "网页依据", kind: "web", quotes: extra.web_grounded.map(source => ({
      text: source.excerpt, title: source.title, url: safeLink(source.url),
    }))});
  }
  return sections;
}

export function chatActive(status: string): boolean {
  return ["queued", "running", "retry_wait", "cancel_requested"].includes(status);
}

export function canRequestQAIndex(transcriptStatus: string, index: {status: string; reason?: string}): boolean {
  return transcriptStatus === "available" &&
    (index.status === "not_selected" || index.status === "planned" || index.reason === "INDEX_CONFIGURATION_CHANGED");
}

function safeLink(input: string): string | undefined {
  try {
    const url = new URL(input);
    if (["http:", "https:"].includes(url.protocol) && !url.username && !url.password) return url.href;
  } catch {
    return;
  }
}
