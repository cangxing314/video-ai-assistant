export type Collection = {id: string; title: string; revision: number};
export type CollectionPage = {items: Collection[]; next_cursor: string | null};
type Member = {
  video_id: string; title: string; position: number; version_id: string | null;
  note_id: string | null; note_revision: number | null;
  chapters: {title: string; start_ms: number; key_points: {text: string}[]}[];
};
export type Overview = Collection & {items: Member[]};
export type EvidenceLocation = {video: string; version: string; milliseconds: number};

const uuid = /^[a-f0-9]{8}(?:-[a-f0-9]{4}){3}-[a-f0-9]{12}$/i;

export function evidenceLocation(url: URL): EvidenceLocation | undefined {
  const video = url.searchParams.get("video") ?? "";
  const version = url.searchParams.get("version") ?? "";
  const time = url.searchParams.get("t") ?? "";
  const milliseconds = Number(time);
  if (!uuid.test(video) || !uuid.test(version) || !/^\d+$/.test(time) || !Number.isSafeInteger(milliseconds)) return;
  return {video, version, milliseconds};
}

export function workspaceLink(base: URL, video: string, version?: string, milliseconds?: number): URL {
  const url = new URL(base);
  url.searchParams.set("video", video);
  url.searchParams.delete("version");
  url.searchParams.delete("t");
  if (version && milliseconds !== undefined) {
    url.searchParams.set("version", version);
    url.searchParams.set("t", String(milliseconds));
  }
  return url;
}

export function renderCollection(list: HTMLOListElement, overview: Overview, base: URL) {
  list.replaceChildren(...overview.items.map(member => {
    const item = document.createElement("li");
    item.value = member.position;
    const heading = document.createElement("div");
    heading.className = "collection-member-heading";
    const link = document.createElement("a");
    link.href = workspaceLink(base, member.video_id).href;
    link.textContent = member.title;
    const status = document.createElement("span");
    status.className = "meta";
    status.textContent = member.note_revision !== null ? "笔记修订 " + member.note_revision : "图文笔记尚未就绪";
    heading.append(link, status);
    item.append(heading);
    const chapters = member.chapters.filter(chapter => chapter.key_points?.length);
    if (chapters.length && member.version_id) {
      const version = member.version_id;
      const details = document.createElement("details");
      const summary = document.createElement("summary");
      summary.textContent = "查看要点";
      details.append(summary);
      for (const chapter of chapters) {
        const reference = document.createElement("a");
        reference.href = workspaceLink(base, member.video_id, version, chapter.start_ms).href;
        reference.textContent = chapter.title;
        const points = document.createElement("ul");
        for (const point of chapter.key_points) {
          const entry = document.createElement("li");
          entry.textContent = point.text;
          points.append(entry);
        }
        details.append(reference, points);
      }
      item.append(details);
    }
    return item;
  }));
}
