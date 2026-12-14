/** The date and time of a span, to the second, in the reader's locale and time zone. */
export function when(ns: number): string {
  return new Date(ns / 1e6).toLocaleString(undefined, { day: "2-digit", month: "short", hour: "2-digit", minute: "2-digit", second: "2-digit" });
}

/** How long ago, in words. */
export function ago(ns: number): string {
  const s = Math.max(0, (Date.now() - ns / 1e6) / 1000);
  if (s < 90) return "just now";
  if (s < 5400) return `${Math.round(s / 60)} min ago`;
  if (s < 129600) return `${Math.round(s / 3600)} h ago`;
  return `${Math.round(s / 86400)} days ago`;
}
