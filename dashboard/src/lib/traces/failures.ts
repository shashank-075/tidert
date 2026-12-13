import { parseToolError } from "./insights";
import type { Step, Trace } from "./tree";

export type Failure = {
  source: "tool" | "tool_result" | "model" | "agent" | "interrupted" | "runtime" | "unknown";
  code: string;
  message: string;
  fix: string;
  upstreamStatus: number | null;
  raw: string;
};

function attr(s: Step, suffix: string): unknown {
  for (const [k, v] of Object.entries(s.attributes)) if (k === suffix || k.endsWith("." + suffix)) return v;
  return undefined;
}

function longest(...texts: unknown[]): string {
  return texts.filter((t): t is string => typeof t === "string" && t.trim() !== "").sort((a, b) => b.length - a.length)[0] ?? "";
}

function fixOf(raw: string): string {
  const text = raw.replace(/^tool=[^:]+:\s*/, "");
  try {
    const j = JSON.parse(text);
    const f = j?.error?.fix ?? j?.fix;
    return typeof f === "string" ? f : "";
  } catch {
    const m = /"fix"\s*:\s*"((?:[^"\\]|\\.)*)/.exec(text);
    return m ? m[1].replace(/\\n/g, "\n").replace(/\\"/g, '"') : "";
  }
}

/** Everything a trace knows about why a step failed: its status, its tool error, what the provider said, the runtime's exceptions. */
export function explainFailure(s: Step): Failure | null {
  const interrupted = s.events.find((e) => e.name === "turn.interrupted");
  if (interrupted && !s.error) {
    const reason = String(interrupted.attributes["reason"] ?? attr(s, "turn.interrupted_by") ?? "no reason was given");
    const phase = String(interrupted.attributes["phase"] ?? "");
    return { source: "interrupted", code: "", message: phase ? `${reason} (while ${phase})` : reason, fix: "", upstreamStatus: null, raw: "" };
  }
  const exception = s.events.find((e) => e.name === "exception");
  const exceptionMessage = exception ? Object.entries(exception.attributes).find(([k]) => k.endsWith("exception.message"))?.[1] : undefined;
  if (!s.error && !s.endedOnError && !exception) return null;
  const raw = longest(s.statusMessage, attr(s, "tool.error"), exceptionMessage);
  if (s.kind === "model") {
    const detail = longest(attr(s, "error.detail"));
    const status = Number(attr(s, "error.upstream_status"));
    return {
      source: "model",
      code: String(attr(s, "error.code") ?? attr(s, "error.type") ?? ""),
      message: detail || raw || "The provider refused the call without a message.",
      fix: "",
      upstreamStatus: Number.isFinite(status) && status > 0 ? status : null,
      raw,
    };
  }
  if (!raw) {
    if (s.endedOnError) return { source: "agent", code: "", message: "The agent stopped right after a failed step; that step is listed below.", fix: "", upstreamStatus: null, raw: "" };
    return { source: "unknown", code: "", message: `No reason was recorded: ${s.service} marked this step failed without a message.`, fix: "", upstreamStatus: null, raw: "" };
  }
  const parsed = parseToolError(raw);
  return {
    source: attr(s, "tool.error_in_result") === true ? "tool_result" : s.kind === "tool" || s.kind === "handoff" ? "tool" : exception ? "runtime" : "agent",
    code: parsed.code || String(attr(s, "turn.code") ?? (exception ? Object.entries(exception.attributes).find(([k]) => k.endsWith(".error.source"))?.[1] : undefined) ?? ""),
    message: parsed.message,
    fix: fixOf(raw),
    upstreamStatus: null,
    raw,
  };
}

/** The failed steps under a step, in the order they happened: what an agent, a delegation or a whole turn tripped on. */
export function failedUnder(s: Step): Step[] {
  const out: Step[] = [];
  const walk = (x: Step) => {
    for (const c of x.children) {
      if (c.error || (c.kind !== "agent" && c.events.some((e) => e.name === "exception"))) out.push(c);
      walk(c);
    }
  };
  walk(s);
  return out.sort((a, b) => a.start - b.start);
}

export function agentOfStep(t: Trace, s: Step): string {
  let p: Step | undefined = s;
  while (p && p.kind !== "agent") p = p.parentId ? t.steps.get(p.parentId) : undefined;
  return p?.label ?? "";
}

export type Severity = "low" | "medium" | "high" | "blocking";

export type ProblemReport = { summary: string; tried: string; blocker: string; severity: Severity | string; needs: string; tool: string };

/** The problem an agent reported through report_problem on this step, if it is such a call. */
export function reportOf(s: Step): ProblemReport | null {
  const a = s.attributes;
  const text = (k: string) => String(Object.entries(a).find(([key]) => key.endsWith(`.report.${k}`))?.[1] ?? "").trim();
  const summary = text("summary");
  if (!summary) return null;
  return { summary, tried: text("tried"), blocker: text("blocker"), severity: text("severity").toLowerCase(), needs: text("needs"), tool: text("tool") };
}

/** Every problem reported in a step's subtree, with the step that carries it. */
export function reportsUnder(s: Step): { step: Step; report: ProblemReport }[] {
  const out: { step: Step; report: ProblemReport }[] = [];
  const walk = (x: Step) => {
    const r = reportOf(x);
    if (r) out.push({ step: x, report: r });
    x.children.forEach(walk);
  };
  s.children.forEach(walk);
  return out;
}

export const SEVERITY_TONE: Record<string, string> = {
  blocking: "border-destructive/50 text-destructive",
  high: "border-orange-500/50 text-orange-400",
  medium: "border-amber-500/50 text-amber-400",
  low: "border-sky-500/40 text-sky-400",
};
