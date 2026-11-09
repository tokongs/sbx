export function formatSize(bytes: number): string {
  const units = ["B", "KiB", "MiB", "GiB", "TiB"];
  let i = 0;

  while (bytes >= 1024 && i < units.length - 1) {
    bytes /= 1024;
    i++;
  }

  return `${bytes.toFixed(i ? 1 : 0)} ${units[i]}`;
}

/** formatDuration renders milliseconds as a short duration like "3h 12m" or "45s". */
export function formatDuration(ms: number): string {
  const s = Math.max(0, Math.floor(ms / 1000));
  const d = Math.floor(s / 86400);
  const h = Math.floor((s % 86400) / 3600);
  const m = Math.floor((s % 3600) / 60);

  if (d) return `${d}d ${h}h`;
  if (h) return `${h}h ${m}m`;
  if (m) return `${m}m ${s % 60}s`;

  return `${s}s`;
}

/** formatTime renders a timestamp relative to today, e.g. "14:03" or "8 Nov 14:03". */
export function formatTime(iso: string): string {
  const t = new Date(iso);
  const time = t.toLocaleTimeString([], { hour: "2-digit", minute: "2-digit" });

  if (t.toDateString() === new Date().toDateString()) {
    return time;
  }

  return `${t.toLocaleDateString([], { day: "numeric", month: "short" })} ${time}`;
}

/** errorMessage extracts the message of an error returned by a Go service call. */
export function errorMessage(err: unknown): string {
  if (err instanceof Error) return cleanError(err.message);
  if (typeof err === "object" && err && "message" in err) return cleanError(String(err.message));

  return cleanError(String(err));
}

/** cleanError drops the "1 error occurred: *" wrapping the Firecracker SDK puts around single errors. */
export function cleanError(msg: string): string {
  return msg.replace(/^1 error occurred:\s*\*\s*/, "").trim();
}

/** stripAnsi removes terminal escape sequences and carriage returns from console output. */
export function stripAnsi(s: string): string {
  // eslint-disable-next-line no-control-regex
  return s.replace(/\x1b\[[0-9;?]*[ -/]*[@-~]|\x1b[()][0-9A-B]|\r/g, "");
}

/** describeSource turns an image's source into something short to show. */
export function describeSource(source: string): string {
  if (source.startsWith("dockerfile:")) return `Dockerfile in ${source.slice("dockerfile:".length)}`;
  if (source.startsWith("upload:")) return `Imported from ${source.slice("upload:".length)}`;
  if (source.startsWith("http")) return source.split("/").slice(-1)[0] || source;

  return source;
}

/** splitList splits a comma- or whitespace-separated list, dropping empty entries. */
export function splitList(s: string): string[] {
  return s.split(/[\s,]+/).filter(Boolean);
}

/** describeNetwork summarizes a network allowlist. */
export function describeNetwork(allow: string[] | null | undefined): string {
  if (!allow?.length) return "no network";
  if (allow.includes("*")) return "full network";

  return `network: ${allow.join(", ")}`;
}

/** sandboxRef is how commands refer to a sandbox: its name if it has one, else its ID. */
export function sandboxRef(sb: { id: string; name?: string }): string {
  return sb.name || sb.id;
}

/** describeResources summarizes a sandbox's CPUs, memory and disk, or returns "" if they aren't known. */
export function describeResources(r: { cpus?: number; memoryMiB?: number; diskGiB?: number } | undefined): string {
  if (!r?.cpus) return "";

  const memory = (r.memoryMiB ?? 0) % 1024 === 0 ? `${(r.memoryMiB ?? 0) / 1024} GiB` : `${r.memoryMiB} MiB`;

  return `${r.cpus} CPU · ${memory} RAM · ${r.diskGiB} GiB disk`;
}
