const PALETTE = [1, 2, 3, 4, 5].map((n) => `hsl(var(--agent-${n}))`);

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

/** Agents coloured in the order they first appear, so the first agent of a trace is always the first colour and two agents never share one until the palette runs out. */
export function orderedAgentColors(labels: string[]): Map<string, string> {
  const out = new Map<string, string>();
  for (const l of labels) if (!out.has(l)) out.set(l, PALETTE[out.size % PALETTE.length]);
  return out;
}

const MARKS: Record<string, { color: string; label: string }> = {
  "context compacting": { color: "hsl(var(--chart-3))", label: "Compaction started" },
  "context compacted": { color: "hsl(var(--chart-3))", label: "Context compacted" },
  "summary prepared": { color: "hsl(var(--chart-4))", label: "Summary prepared" },
  "segment summarized": { color: "hsl(var(--chart-4))", label: "Segment summarized" },
  "model call retried": { color: "hsl(var(--warning))", label: "Model call retried" },
  "approval requested": { color: "hsl(var(--info))", label: "Waiting for approval" },
  "approval granted": { color: "hsl(var(--chart-2))", label: "Approved" },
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
