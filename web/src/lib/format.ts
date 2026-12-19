const full = new Intl.DateTimeFormat("en-GB", { dateStyle: "medium", timeStyle: "medium", timeZone: "UTC" });
const hour = new Intl.DateTimeFormat("en-GB", { hour: "2-digit", minute: "2-digit", timeZone: "UTC" });
const integer = new Intl.NumberFormat("en-US");
const compact = new Intl.NumberFormat("en-US", { notation: "compact", maximumFractionDigits: 1 });

export const formatTime = (iso: string) => full.format(new Date(iso));
export const formatHour = (iso: string) => hour.format(new Date(iso));
export const formatCount = (n: number) => (n < 10_000 ? integer : compact).format(n);
export const formatInteger = (n: number) => integer.format(n);

export function formatDuration(ms: number | null | undefined): string {
  if (ms === null || ms === undefined) return "–";
  if (ms < 1) return "< 1 ms";
  if (ms < 1000) return `${ms < 10 ? ms.toFixed(1).replace(/\.0$/, "") : Math.round(ms)} ms`;
  if (ms < 60_000) return `${(ms / 1000).toFixed(ms < 10_000 ? 1 : 0)} s`;
  if (ms < 3_600_000) return `${Math.round(ms / 60_000)} min`;
  return `${(ms / 3_600_000).toFixed(1)} h`;
}

export function formatBytes(n: number | null): string {
  if (n === null) return "–";
  return n < 1024 ? `${n} B` : `${(n / 1024).toFixed(1)} KiB`;
}

export const shortId = (id: string) => id.slice(-12);

/** UUIDv4 that also works on plain-HTTP origins, unlike crypto.randomUUID. */
export function randomKey(): string {
  const hex = Array.from(crypto.getRandomValues(new Uint8Array(16)), (b) => b.toString(16).padStart(2, "0")).join("");
  return `ui-${hex}`;
}
