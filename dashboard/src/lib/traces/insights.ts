import type { Step, Trace } from "./tree";

export type Prices = { input: number; output: number; cacheRead: number; cacheWrite: number };
export type PriceBook = (model: string) => Prices | undefined;
export type Windows = (model: string) => number | undefined;

export type CostSlice = { key: string; label: string; cost: number; calls: number; tokens: number };
export type TokenMix = { fresh: number; cacheRead: number; cacheWrite: number; output: number };
export type MoneyMix = TokenMix & { priced: boolean };
export type ErrorGroup = { key: string; code: string; message: string; tool: string; steps: Step[] };
export type ContextPoint = { at: number; tokens: number; agent: string; stepId: string; model: string };
export type Insight = { tone: "bad" | "warn" | "info" | "good"; title: string; detail?: string; stepId?: string; filter?: "errors" };

const models = (t: Trace) => [...t.steps.values()].filter((s) => s.kind === "model");

export function agentOf(s: Step, steps: Map<string, Step>): string {
  let p: Step | undefined = s;
  while (p && p.kind !== "agent") p = p.parentId ? steps.get(p.parentId) : undefined;
  return p?.label ?? s.service;
}

export function freshInput(s: Step): number {
  return Math.max(0, s.tokensIn - s.cacheRead - s.cacheWrite);
}

export function costByAgent(t: Trace): CostSlice[] {
  const m = new Map<string, CostSlice>();
  for (const s of models(t)) {
    const a = agentOf(s, t.steps);
    const c = m.get(a) ?? { key: a, label: a, cost: 0, calls: 0, tokens: 0 };
    c.cost += s.cost;
    c.calls += 1;
    c.tokens += s.tokensIn + s.tokensOut;
    m.set(a, c);
  }
  return [...m.values()].sort((x, y) => y.cost - x.cost);
}

export function costByModel(t: Trace): CostSlice[] {
  const m = new Map<string, CostSlice>();
  for (const s of models(t)) {
    const c = m.get(s.detail) ?? { key: s.detail, label: s.detail, cost: 0, calls: 0, tokens: 0 };
    c.cost += s.cost;
    c.calls += 1;
    c.tokens += s.tokensIn + s.tokensOut;
    m.set(s.detail, c);
  }
  return [...m.values()].sort((x, y) => y.cost - x.cost);
}

export function tokenMix(t: Trace): TokenMix {
  const mix = { fresh: 0, cacheRead: 0, cacheWrite: 0, output: 0 };
  for (const s of models(t)) {
    mix.fresh += freshInput(s);
    mix.cacheRead += s.cacheRead;
    mix.cacheWrite += s.cacheWrite;
    mix.output += s.tokensOut;
  }
  return mix;
}

export function moneyMix(t: Trace, prices: PriceBook): MoneyMix {
  const mix = { fresh: 0, cacheRead: 0, cacheWrite: 0, output: 0, priced: true };
  for (const s of models(t)) {
    const p = prices(String(s.attributes["gen_ai.request.model"] ?? s.detail));
    if (!p) {
      mix.priced = false;
      continue;
    }
    mix.fresh += (freshInput(s) / 1000) * p.input;
    mix.cacheRead += (s.cacheRead / 1000) * p.cacheRead;
    mix.cacheWrite += (s.cacheWrite / 1000) * p.cacheWrite;
    mix.output += (s.tokensOut / 1000) * p.output;
  }
  return mix;
}

export function parseToolError(raw: string): { code: string; message: string } {
  const text = raw.replace(/^tool=[^:]+:\s*/, "");
  try {
    const j = JSON.parse(text);
    const e = j?.error ?? j;
    const message = typeof e?.message === "string" ? e.message : typeof e === "string" ? e : text;
    return { code: typeof e?.code === "string" ? e.code : "", message };
  } catch {
    const code = /"code"\s*:\s*"([^"]*)"/.exec(text)?.[1] ?? "";
    const m = /"message"\s*:\s*"((?:[^"\\]|\\.)*)("?)/.exec(text);
    if (!m) return { code, message: text };
    const body = m[1].replace(/\\n/g, "\n").replace(/\\"/g, '"').replace(/\\\\/g, "\\");
    return { code, message: m[2] ? body : `${body}…` };
  }
}

export function errorGroups(t: Trace): ErrorGroup[] {
  const m = new Map<string, ErrorGroup>();
  for (const s of t.steps.values()) {
    if (!s.error) continue;
    const { code, message } = parseToolError(s.statusMessage || "failed");
    const head = message.split(/[.:]\s/)[0].slice(0, 120);
    const key = `${s.detail}|${code}|${head}`;
    const g = m.get(key) ?? { key, code, message, tool: s.kind === "model" ? s.detail : s.label, steps: [] };
    g.steps.push(s);
    m.set(key, g);
  }
  return [...m.values()].sort((x, y) => y.steps.length - x.steps.length || x.steps[0].start - y.steps[0].start);
}

export function contextSeries(t: Trace): ContextPoint[] {
  return models(t)
    .map((s) => ({ at: s.start, tokens: s.tokensIn, agent: agentOf(s, t.steps), stepId: s.id, model: String(s.attributes["gen_ai.request.model"] ?? s.detail) }))
    .sort((a, b) => a.at - b.at);
}

export function waitTime(t: Trace): { id: string; ms: number } | null {
  let best: { id: string; ms: number } | null = null;
  for (const s of t.steps.values()) {
    if (s.kind !== "tool" && s.kind !== "model") continue;
    const ms = s.end - s.start;
    if (!best || ms > best.ms) best = { id: s.id, ms };
  }
  return best;
}

const pct = (v: number) => `${Math.round(v * 100)}%`;
const money = (v: number) => (v >= 0.1 ? `$${v.toFixed(2)}` : v >= 0.01 ? `$${v.toFixed(3)}` : `$${v.toFixed(4)}`);
const tokens = (n: number) => (n >= 1e6 ? `${(n / 1e6).toFixed(1)}M` : n >= 1000 ? `${Math.round(n / 1000)}k` : String(n));
const ms = (v: number) => (v >= 10000 ? `${Math.round(v / 1000)} s` : v >= 1000 ? `${(v / 1000).toFixed(1)} s` : `${Math.round(v)} ms`);

export function insights(t: Trace, prices: PriceBook, windows: Windows): Insight[] {
  const out: Insight[] = [];
  const errs = errorGroups(t);
  const stopped = [...t.steps.values()].filter((s) => s.kind === "agent" && s.endedOnError);
  if (errs.length) {
    const g = errs[0];
    const n = errs.reduce((a, e) => a + e.steps.length, 0);
    out.push({
      tone: "bad",
      title: `${n} failed${stopped.length ? ` · ${stopped.length} agent${stopped.length > 1 ? "s" : ""} stopped` : ""}`,
      detail: `${g.steps.length}× ${g.tool}${g.code ? ` (${g.code})` : ""}: ${g.message}`,
      stepId: g.steps[0].id,
      filter: "errors",
    });
  }
  const agents = costByAgent(t);
  if (t.cost > 0 && agents.length > 1) {
    const top = agents[0];
    out.push({ tone: "info", title: `${top.label} ${pct(top.cost / t.cost)} of cost`, detail: agents.map((a) => `${a.label} ${money(a.cost)} · ${a.calls} calls`).join("   ") });
  }
  const mix = tokenMix(t);
  const input = mix.fresh + mix.cacheRead + mix.cacheWrite;
  if (input > 0) {
    const read = mix.cacheRead / input;
    const mm = moneyMix(t, prices);
    const writeCost = mm.priced ? ` (${money(mm.cacheWrite)})` : "";
    out.push({
      tone: read >= 0.6 ? "good" : read >= 0.3 ? "warn" : "bad",
      title: `Cache ${pct(read)} read`,
      detail: `${tokens(mix.cacheRead)} read, ${tokens(mix.cacheWrite)} written${writeCost}, ${tokens(mix.fresh)} sent fresh`,
    });
  }
  const ctx = contextSeries(t);
  if (ctx.length) {
    const peak = ctx.reduce((a, p) => (p.tokens > a.tokens ? p : a));
    const w = windows(peak.model);
    out.push({
      tone: w && peak.tokens / w > 0.8 ? "bad" : w && peak.tokens / w > 0.5 ? "warn" : "info",
      title: `Context peak ${tokens(peak.tokens)}${w ? ` · ${pct(peak.tokens / w)} of window` : ""}`,
      detail: `in ${peak.agent}${w ? `, window ${tokens(w)}` : ""}`,
      stepId: peak.stepId,
    });
  }
  const slow = waitTime(t);
  if (slow && t.duration > 0) {
    const s = t.steps.get(slow.id)!;
    out.push({ tone: slow.ms / t.duration > 0.3 ? "warn" : "info", title: `Longest ${s.kind === "model" ? s.detail : s.label} ${ms(slow.ms)}`, detail: `${pct(slow.ms / t.duration)} of the trace, in ${agentOf(s, t.steps)}`, stepId: s.id });
  }
  return out;
}
