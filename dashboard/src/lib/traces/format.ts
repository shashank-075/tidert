const PALETTE = ["#7c8cff", "#b07cff", "#3fbfc6", "#f5a524", "#ff7ab6", "#3ecf8e", "#5aa9ff"];

export const usd = (v: number) => (v >= 0.1 ? `$${v.toFixed(2)}` : v >= 0.01 ? `$${v.toFixed(3)}` : `$${v.toFixed(4)}`);
export const dur = (ms: number) =>
  ms >= 10000 ? `${(ms / 1000).toFixed(0)}s` : ms >= 1000 ? `${(ms / 1000).toFixed(1)}s` : ms >= 9.95 ? `${Math.round(ms)}ms` : ms >= 1 ? `${ms.toFixed(1)}ms` : ms > 0 ? `${Math.round(ms * 1000)}µs` : "0ms";
export const tok = (n: number) => (n >= 1e6 ? `${(n / 1e6).toFixed(1)}M` : n >= 1000 ? `${(n / 1000).toFixed(n >= 10000 ? 0 : 1)}k` : String(n));

/** Each agent keeps one colour across the trace: its bar, its model calls and its tools. */
export function agentColor(label: string): string {
  let h = 0;
  for (let i = 0; i < label.length; i++) h = (h * 31 + label.charCodeAt(i)) >>> 0;
  return PALETTE[h % PALETTE.length];
}

export const firstColor = PALETTE[0];

const MARKS: Record<string, { color: string; label: string }> = {
  "context compacting": { color: "#f5a524", label: "Compaction started" },
  "context compacted": { color: "#f5a524", label: "Context compacted" },
  "summary prepared": { color: "#b07cff", label: "Summary prepared" },
  "segment summarized": { color: "#b07cff", label: "Segment summarized" },
  "model call retried": { color: "#ff8a4c", label: "Model call retried" },
  "approval requested": { color: "#5aa9ff", label: "Waiting for approval" },
  "approval granted": { color: "#3ecf8e", label: "Approved" },
  "approval denied": { color: "hsl(var(--destructive))", label: "Approval denied" },
  exception: { color: "hsl(var(--destructive))", label: "Error" },
};

/** The runtime events worth a marker on the waterfall; context measurements are drawn in the Context tab instead. */
export function markOf(name: string, attrs: Record<string, unknown>): { color: string; label: string } | null {
  const m = MARKS[name];
  if (!m) return null;
  if (name === "context compacted") {
    const freed = Object.entries(attrs).find(([k]) => k.endsWith("compact.tokens_freed"))?.[1];
    if (freed === 0) return { color: "hsl(var(--destructive))", label: "Compaction freed nothing" };
  }
  return m;
}

const COMPACTION_REASONS: Record<string, string> = {
  threshold: "the next request reached the trigger",
  threshold_at_rest: "above the trigger between two turns",
  provider_refused: "the provider refused the request as too long",
  model_change: "the new model has a smaller window",
  requested: "asked by a person or a client",
  hook: "a hook of the app",
  recap_update: "recap completed, no message removed",
};

export function compactionReason(reason: string): string {
  return COMPACTION_REASONS[reason] ?? reason;
}
