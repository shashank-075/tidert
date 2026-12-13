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

export function eventValue(attrs: Record<string, unknown>, suffix: string): number | undefined {
  for (const [k, v] of Object.entries(attrs)) {
    if (k === suffix || k.endsWith("." + suffix)) {
      const n = typeof v === "number" ? v : typeof v === "string" && v !== "" ? Number(v) : NaN;
      return Number.isFinite(n) ? n : undefined;
    }
  }
  return undefined;
}

export type RuntimeEvent = { stepId: string; agent: string; name: string; at: number; attributes: Record<string, unknown> };

export function runtimeEvents(t: Trace): RuntimeEvent[] {
  const out: RuntimeEvent[] = [];
  for (const s of t.steps.values()) for (const e of s.events) out.push({ stepId: s.id, agent: agentOf(s, t.steps), name: e.name, at: e.at, attributes: e.attributes });
  return out.sort((a, b) => a.at - b.at);
}

export function detect(t: Trace): Insight[] {
  const out: Insight[] = [];
  const events = runtimeEvents(t);
  const compactions = events.filter((e) => e.name === "context compacted");
  const empty = compactions.filter((e) => (eventValue(e.attributes, "compact.tokens_freed") ?? 1) === 0);
  if (empty.length) {
    out.push({ tone: "bad", title: `Compaction freed nothing${empty.length > 1 ? ` ×${empty.length}` : ""}`, detail: "The runtime compacted the context but removed no message: the context stays as full, and the next calls stay as expensive. Check the compaction settings and what the agent keeps.", stepId: empty[0].stepId });
  } else if (compactions.length >= 2) {
    out.push({ tone: "warn", title: `${compactions.length} compactions in one message`, detail: "The context filled up several times within one message: a tool probably returns very large results.", stepId: compactions[0].stepId });
  }
  const pressure = events.filter((e) => e.name === "context measured").map((e) => ({ e, p: eventValue(e.attributes, "context.pressure") ?? 0 }));
  const high = pressure.reduce<{ e: RuntimeEvent; p: number } | null>((m, x) => (!m || x.p > m.p ? x : m), null);
  if (high && high.p >= 0.9) {
    out.push({ tone: "bad", title: `Context at ${Math.round(high.p * 100)}% of the limit`, detail: "Near the limit the runtime compacts and shortens tool results, and the model may repeat work it can no longer see.", stepId: high.e.stepId });
  }
  const retries = events.filter((e) => e.name === "model call retried");
  if (retries.length) {
    out.push({ tone: "warn", title: `${retries.length} model call${retries.length > 1 ? "s" : ""} retried`, detail: retries.map((r) => String(Object.entries(r.attributes).find(([k]) => k.endsWith("retry.code"))?.[1] ?? "")).filter(Boolean).join(", "), stepId: retries[0].stepId });
  }
  for (const agent of t.steps.values()) {
    if (agent.kind !== "agent") continue;
    const counts = new Map<string, number>();
    for (const c of agent.children) if (c.kind === "tool") counts.set(c.label, (counts.get(c.label) ?? 0) + 1);
    const top = [...counts.entries()].sort((a, b) => b[1] - a[1])[0];
    const models = agent.children.filter((c) => c.kind === "model").length;
    if (top && top[1] >= 8 && models >= 8) {
      out.push({ tone: "warn", title: `${agent.label} called ${top[0]} ${top[1]}×`, detail: `${models} model calls in one turn: the agent may be looping. Open its steps to see whether each call returned what it needed.`, stepId: agent.id });
      break;
    }
  }
  const firstCalls = new Set<string>();
  for (const a of t.steps.values()) {
    const first = a.kind === "agent" ? a.children.find((c) => c.kind === "model") : undefined;
    if (first) firstCalls.add(first.id);
  }
  const cut = [...t.steps.values()].filter((s) => s.kind === "model" && s.attributes["gen_ai.response.finish_reasons"] === "length");
  if (cut.length) {
    out.push({ tone: "bad", title: `Answer cut at the token limit${cut.length > 1 ? ` ×${cut.length}` : ""}`, detail: "The model stopped because it reached max_tokens, not because it had finished: its answer or tool call is incomplete. Raise the limit or ask for a shorter answer.", stepId: cut[0].id });
  }
  const churn = [...t.steps.values()].filter((s) => s.kind === "model" && !firstCalls.has(s.id) && s.tokensIn > 2000 && s.cacheWrite / s.tokensIn > 0.5);
  if (churn.length >= 3) {
    out.push({ tone: "warn", title: `Cache rewritten on ${churn.length} calls`, detail: "After an agent's first call, more than half of the input was written to the cache again on each of these calls: something early in the prompt changes between calls.", stepId: churn[0].id });
  }
  return out;
}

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
  out.splice(errs.length ? 1 : 0, 0, ...detect(t));
  const slow = waitTime(t);
  if (slow && t.duration > 0) {
    const s = t.steps.get(slow.id)!;
    out.push({ tone: slow.ms / t.duration > 0.3 ? "warn" : "info", title: `Longest ${s.kind === "model" ? s.detail : s.label} ${ms(slow.ms)}`, detail: `${pct(slow.ms / t.duration)} of the trace, in ${agentOf(s, t.steps)}`, stepId: s.id });
  }
  return out;
}
