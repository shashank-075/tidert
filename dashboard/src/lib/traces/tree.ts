import type { TraceSpan } from "@/lib/api/traces";
import { orderedAgentColors, tok } from "@/lib/traces/format";

export type StepKind = "agent" | "model" | "tool" | "handoff" | "span";

export type Step = {
  id: string;
  parentId: string | null;
  kind: StepKind;
  label: string;
  detail: string;
  service: string;
  start: number;
  end: number;
  cost: number;
  total: number;
  error: boolean;
  retry: boolean;
  endedOnError: boolean;
  statusMessage: string;
  tokensIn: number;
  tokensOut: number;
  cacheRead: number;
  cacheWrite: number;
  provider: string;
  attributes: Record<string, unknown>;
  events: StepEvent[];
  children: Step[];
};

export type StepEvent = { name: string; at: number; attributes: Record<string, unknown> };

export type Trace = {
  id: string;
  roots: Step[];
  steps: Map<string, Step>;
  duration: number;
  cost: number;
  tokens: number;
  modelCalls: number;
  toolCalls: number;
  errors: number;
  agents: number;
  slowestModel: string | null;
  colors: Map<string, string>;
};

const num = (v: unknown) => (typeof v === "number" ? v : typeof v === "string" && v !== "" && !isNaN(+v) ? +v : 0);
const str = (v: unknown) => (typeof v === "string" ? v : "");

/** An attribute by its name without the emitter's prefix (`tool.call_id` matches `tide.tool.call_id`). */
export function attr(a: Record<string, unknown>, suffix: string): unknown {
  for (const k of Object.keys(a)) if (k === suffix || k.endsWith("." + suffix)) return a[k];
  return undefined;
}

export function shortModel(m: string): string {
  return m.includes("/") ? m.slice(m.lastIndexOf("/") + 1) : m;
}

function classify(s: TraceSpan): Pick<Step, "kind" | "label" | "detail"> {
  const a = s.attributes ?? {};
  if (s.name === "context compacted") {
    const before = num(attr(a, "compact.tokens_before"));
    const after = num(attr(a, "compact.tokens_after"));
    return { kind: "span", label: "Compaction", detail: before || after ? `${tok(before)} → ${tok(after)}` : "" };
  }
  const model = str(a["gen_ai.request.model"]);
  if (model || s.name.startsWith("chat ")) {
    return { kind: "model", label: "Model call", detail: shortModel(model || s.name.slice(5)) };
  }
  if (s.name === "agent turn" || attr(a, "turn_id") !== undefined) {
    return { kind: "agent", label: str(attr(a, "agent_id")) || "agent", detail: "" };
  }
  if (s.name.startsWith("tool ")) {
    const tool = str(attr(a, "tool.name")) || s.name.slice(5);
    if (tool === "agent_spawn.agent" || tool.endsWith(".agent") || tool === "agent") {
      return { kind: "handoff", label: "Delegate", detail: tool };
    }
    const short = tool.includes(".") ? tool.slice(tool.lastIndexOf(".") + 1) : tool;
    return { kind: "tool", label: short, detail: tool };
  }
  return { kind: "span", label: s.name, detail: s.service };
}

const CONTEXT_STEPS = new Set(["context measured", "context compacting", "context compacted", "summary prepared", "segment summarized"]);

export function buildTrace(input: TraceSpan[]): Trace {
  const ids = new Set(input.map((s) => s.span_id));
  const folded = new Map<string, NonNullable<TraceSpan["events"]>>();
  const spans = input.filter((s) => {
    if (!CONTEXT_STEPS.has(s.name) || !s.parent_span_id || !ids.has(s.parent_span_id)) return true;
    const evs = s.events?.length ? s.events : [{ name: s.name, time_ns: s.start_ns, attributes: s.attributes }];
    folded.set(s.parent_span_id, [...(folded.get(s.parent_span_id) ?? []), ...evs]);
    return s.name === "context compacted";
  }).map((s) => {
    if (s.name !== "context compacted") return s;
    const began = input.filter((o) => o.name === "context compacting" && o.parent_span_id === s.parent_span_id && o.start_ns <= s.start_ns).reduce<number | null>((m, o) => (m == null || o.start_ns > m ? o.start_ns : m), null);
    return began == null ? s : { ...s, start_ns: began, end_ns: Math.max(s.end_ns, s.start_ns) };
  });
  const t0 = spans.length ? Math.min(...spans.map((s) => s.start_ns)) : 0;
  const steps = new Map<string, Step>();
  for (const s of spans) {
    const a = s.attributes ?? {};
    const c = classify(s);
    steps.set(s.span_id, {
      id: s.span_id,
      parentId: s.parent_span_id || null,
      ...c,
      service: s.service,
      start: (s.start_ns - t0) / 1e6,
      end: (Math.max(s.end_ns, s.start_ns) - t0) / 1e6,
      cost: s.cost_usd || 0,
      total: 0,
      error: !!s.is_error,
      retry: false,
      endedOnError: false,
      statusMessage: s.status_message || str(attr(a, "tool.error")) || "",
      tokensIn: num(a["gen_ai.usage.input_tokens"]),
      tokensOut: num(a["gen_ai.usage.output_tokens"]),
      cacheRead: num(a["gateway.usage.cache_read_tokens"]),
      cacheWrite: num(a["gateway.usage.cache_write_tokens"]),
      provider: str(a["gateway.served_by"]) || str(a["gen_ai.system"]),
      attributes: a,
      events: [...(s.events ?? []), ...(folded.get(s.span_id) ?? [])].map((e) => ({ name: e.name, at: (e.time_ns - t0) / 1e6, attributes: e.attributes ?? {} })).sort((x, y) => x.at - y.at),
      children: [],
    });
  }
  const roots: Step[] = [];
  for (const st of steps.values()) {
    const p = st.parentId ? steps.get(st.parentId) : undefined;
    if (p) p.children.push(st);
    else roots.push(st);
  }
  for (const st of steps.values()) {
    const hand = st.children.filter((ch) => ch.kind === "handoff");
    if (!hand.length) continue;
    st.children = st.children.filter((ch) => {
      if (ch.kind !== "agent") return true;
      const h = hand.find((x) => ch.start >= x.start - 50 && ch.start <= x.end);
      if (!h) return true;
      h.children.push(ch);
      ch.parentId = h.id;
      return false;
    });
  }
  const byStart = (x: Step, y: Step) => x.start - y.start || (x.kind === "model" ? -1 : y.kind === "model" ? 1 : 0);
  roots.sort(byStart);
  const visit = (st: Step): number => {
    st.children.sort(byStart);
    const failed = new Set<string>();
    for (const ch of st.children) {
      if (ch.kind === "tool") {
        if (ch.error) failed.add(ch.detail);
        else if (failed.has(ch.detail)) ch.retry = true;
      }
    }
    if (st.kind === "agent") {
      const tools = st.children.filter((ch) => ch.kind === "tool");
      st.endedOnError = tools.length > 0 && tools[tools.length - 1].error;
      if (!st.detail) st.detail = st.children.find((ch) => ch.kind === "model")?.detail ?? "";
    }
    st.total = (st.kind === "model" ? st.cost : 0) + st.children.reduce((sum, ch) => sum + visit(ch), 0);
    return st.total;
  };
  roots.forEach(visit);
  const all = [...steps.values()];
  const models = all.filter((s) => s.kind === "model");
  const slowest = models.reduce<Step | null>((m, s) => (!m || s.end - s.start > m.end - m.start ? s : m), null);
  return {
    id: spans[0]?.trace_id ?? "",
    roots,
    steps,
    duration: all.length ? Math.max(...all.map((s) => s.end)) : 0,
    cost: models.reduce((s, m) => s + m.cost, 0),
    tokens: models.reduce((s, m) => s + m.tokensIn + m.tokensOut, 0),
    modelCalls: models.length,
    toolCalls: all.filter((s) => s.kind === "tool" || s.kind === "handoff").length,
    errors: all.filter((s) => s.error).length,
    agents: all.filter((s) => s.kind === "agent").length,
    slowestModel: models.length > 1 && slowest ? slowest.id : null,
    colors: orderedAgentColors(all.filter((s) => s.kind === "agent").sort((a, b) => a.start - b.start).map((s) => s.label)),
  };
}

export type Row = { step: Step; depth: number; open: boolean; hasChildren: boolean };

export function visibleRows(trace: Trace, open: Set<string>, opts: { query?: string; errorsOnly?: boolean } = {}): Row[] {
  const q = (opts.query ?? "").trim().toLowerCase();
  const hit = (s: Step) =>
    (!opts.errorsOnly || s.error || s.endedOnError || reported(s)) && (!q || `${s.label} ${s.detail}`.toLowerCase().includes(q));
  const keep = (s: Step): boolean => hit(s) || s.children.some(keep);
  const filtering = !!q || !!opts.errorsOnly;
  const out: Row[] = [];
  const go = (s: Step, depth: number) => {
    if (!keep(s)) return;
    const isOpen = filtering || open.has(s.id);
    out.push({ step: s, depth, open: isOpen, hasChildren: s.children.length > 0 });
    if (isOpen) s.children.forEach((c) => go(c, depth + 1));
  };
  trace.roots.forEach((r) => go(r, 0));
  return out;
}

const reported = (s: Step) => !!String(attr(s.attributes, "report.summary") ?? "").trim();

export function defaultOpen(trace: Trace): Set<string> {
  const open = new Set<string>();
  const go = (s: Step, depth: number): boolean => {
    if (depth === 0 || s.kind === "handoff" || s.endedOnError || s.children.length <= 12) {
      if (depth < 2 || s.endedOnError) open.add(s.id);
    }
    let holdsReport = false;
    s.children.forEach((c) => {
      if (go(c, depth + 1) || reported(c)) holdsReport = true;
    });
    if (holdsReport) open.add(s.id);
    return holdsReport;
  };
  trace.roots.forEach((r) => go(r, 0));
  return open;
}
