import { useState } from "react";
import { Bot, Check, ChevronRight, Copy, GitFork, Link2, Shrink, Sparkles, Wrench, X } from "lucide-react";
import { cn } from "@/lib/utils";
import type { Step, Trace } from "@/lib/traces/tree";
import { compactionReason, dur, markOf, tok, usd } from "@/lib/traces/format";
import { freshInput } from "@/lib/traces/insights";
import { failedUnder, reportOf, reportsUnder } from "@/lib/traces/failures";
import { ProblemReportDetails, ReportedProblems } from "./ProblemReport";
import { FailedSteps, FailureDetails } from "./FailureDetails";
import { CallContent } from "./CallContent";
import type { ContextPoint, ToolContext } from "@/lib/traces/context";
import { AgentExchange, ContextDiff, ToolExchange } from "./WhatTheAgentSaw";

type PromptBreakdown = { measured: boolean; tokens?: Record<string, number>; pieces?: Record<string, number>; framing?: number; images?: number; tool_list?: { name: string; tokens: number }[] };

const promptPartLabels: [string, string][] = [
  ["instructions", "Instructions"],
  ["tools", "Tool definitions"],
  ["user", "User messages"],
  ["assistant", "Agent replies"],
  ["tool_calls", "Tool calls"],
  ["tool_results", "Tool results"],
];

function promptParts(v: unknown): PromptBreakdown | null {
  return v && typeof v === "object" && typeof (v as PromptBreakdown).measured === "boolean" ? (v as PromptBreakdown) : null;
}

export function PromptParts({ parts }: { parts: PromptBreakdown }) {
  const pieces = parts.pieces ?? {};
  if (!parts.measured || !parts.tokens) {
    const listed = promptPartLabels.filter(([k]) => pieces[k]).map(([k, label]) => `${pieces[k]} ${label.toLowerCase()}`);
    return listed.length > 0 ? <p className="text-[13px] text-muted-foreground">{listed.join(", ")}</p> : null;
  }
  const rows: [string, number][] = promptPartLabels.filter(([k]) => (parts.tokens![k] ?? 0) > 0).map(([k, label]) => [label, parts.tokens![k]]);
  if (parts.framing != null) rows.push(["Framing added by the provider", parts.framing]);
  const total = rows.reduce((a, [, n]) => a + n, 0) || 1;
  return (
    <div className="space-y-1">
      {rows.map(([label, n]) => (
        <div key={label} className="flex items-center gap-2 text-[12.5px]">
          <span className="w-40 flex-none truncate text-muted-foreground">{label}</span>
          <span className="h-[5px] flex-1 overflow-hidden rounded-full bg-border"><i className="block h-full bg-chart-1" style={{ width: `${(n / total) * 100}%` }} /></span>
          <span className="w-16 flex-none text-right tabular-nums">{tok(n)}</span>
        </div>
      ))}
      {parts.images ? <p className="text-[12px] text-muted-foreground">{parts.images} {parts.images === 1 ? "image" : "images"}, counted by the provider only.</p> : null}
      {parts.tool_list && parts.tool_list.length > 0 && (
        <details className="text-[12px]">
          <summary className="cursor-pointer text-muted-foreground">Each tool's definition</summary>
          {parts.tool_list.map((t) => (
            <div key={t.name} className="flex justify-between font-mono"><span className="truncate">{t.name}</span><span className="tabular-nums">{tok(t.tokens)}</span></div>
          ))}
        </details>
      )}
    </div>
  );
}

function useCopy(): [string | null, (key: string, text: string) => void] {
  const [done, setDone] = useState<string | null>(null);
  return [
    done,
    (key, text) => {
      void navigator.clipboard?.writeText(text).then(() => {
        setDone(key);
        setTimeout(() => setDone(null), 1400);
      });
    },
  ];
}

type Props = { step: Step; trace: Trace; color: string; anchor?: DOMRect; running: boolean; onClose: () => void; onOpen?: (id: string) => void; toolContext?: ToolContext; modelContext?: ContextPoint };

function status(s: Step, running: boolean): [string, string] {
  if (running) return ["Running", "hsl(var(--muted-foreground))"];
  if (s.endedOnError) return ["Ended on an error", "hsl(var(--destructive))"];
  if (s.error) return ["Failed", "hsl(var(--destructive))"];
  if (s.retry) return ["Succeeded after a failure", "hsl(var(--chart-4))"];
  return ["Done", "hsl(var(--success))"];
}

export function StepCard({ step: s, trace, color, running, onClose, onOpen, toolContext, modelContext }: Props) {
  const bad = s.error || s.endedOnError;
  const [label, pc] = status(s, running);
  const C = s.kind === "agent" ? Bot : s.kind === "model" ? Sparkles : s.kind === "handoff" ? GitFork : s.kind === "span" && s.label === "Compaction" ? Shrink : Wrench;
  const parent = s.parentId ? trace.steps.get(s.parentId) : undefined;
  const cells: [string, string][] = [
    ["Duration", dur(s.end - s.start)],
    ["Started", `+${dur(s.start)}`],
  ];
  if (s.kind === "model" || s.kind === "agent" || s.kind === "handoff") cells.push(["Cost", usd(s.kind === "model" ? s.cost : s.total)]);
  if (s.kind === "span" && s.label === "Compaction") {
    const n = (suffix: string) => Number(Object.entries(s.attributes).find(([k]) => k.endsWith(suffix))?.[1] ?? NaN);
    const reason = String(Object.entries(s.attributes).find(([k]) => k.endsWith("compact.reason"))?.[1] ?? "");
    const val = (v: number, f: (x: number) => string) => (Number.isFinite(v) ? f(v) : "—");
    cells.push(
      ["Tokens before", val(n("compact.tokens_before"), tok)],
      ["Tokens after", val(n("compact.tokens_after"), tok)],
      ["Freed", val(n("compact.tokens_freed"), tok)],
      ["Messages dropped", val(n("compact.messages_dropped"), String)],
      ["Kept as is", val(n("compact.keep_recent"), (x) => `${x} recent`)],
      ["How", String(Object.entries(s.attributes).find(([k]) => k.endsWith("compact.strategy"))?.[1] ?? "—")],
    );
    if (reason) cells.push(["Why", compactionReason(reason)]);
  }
  if (s.kind === "model") {
    const secs = (s.end - s.start) / 1000;
    const attempts = Number(s.attributes["gateway.attempts"] ?? 1);
    const upstream = Number(s.attributes["gateway.cost.upstream_usd"] ?? NaN);
    const notMeasured = s.attributes["gateway.usage.estimated"] === true;
    const counted = s.attributes["gateway.usage.counted"] === true ? " (counted by the gateway: the provider sent no usage)" : "";
    cells.push(
      ["Tokens in", notMeasured ? "not measured" : tok(s.tokensIn) + counted],
      ["Tokens out", notMeasured ? "not measured" : tok(s.tokensOut) + counted],
      ["Speed", secs > 0 && s.tokensOut > 0 ? `${Math.round(s.tokensOut / secs)} tok/s` : "—"],
      ["Provider", s.provider || "—"],
      ["Attempts", attempts > 1 ? `${attempts} (failover)` : "1"],
      ["Provider cost", Number.isFinite(upstream) ? usd(upstream) : "—"],
    );
    const a = s.attributes;
    const finish = String(a["gen_ai.response.finish_reasons"] ?? "");
    const first = a["gateway.first_token_ns"] != null ? Number(a["gateway.first_token_ns"]) / 1e6 : Number(a["gateway.first_token_ms"] ?? 0);
    cells.push(
      ["Stopped because", finish === "length" ? "token limit" : finish === "tool_calls" ? "tool call" : finish || "—"],
      ["First token", first > 0 ? dur(first) : "—"],
      ["Tools offered", a["gateway.tools_offered"] != null ? String(a["gateway.tools_offered"]) : "—"],
    );
    if (a["gen_ai.request.temperature"] != null || a["gen_ai.request.max_tokens"] != null) {
      cells.push(["Temperature", a["gen_ai.request.temperature"] != null ? String(a["gen_ai.request.temperature"]) : "—"], ["Max tokens", a["gen_ai.request.max_tokens"] != null ? tok(Number(a["gen_ai.request.max_tokens"])) : "—"]);
    }
  }
  if (s.kind === "agent" || s.kind === "handoff") {
    const kids = s.children;
    cells.push(
      ["Model calls", String(kids.filter((k) => k.kind === "model").length)],
      [s.kind === "handoff" ? "Agents" : "Tool calls", String(kids.filter((k) => (s.kind === "handoff" ? k.kind === "agent" : k.kind === "tool" || k.kind === "handoff")).length)],
      ["Errors", String(kids.filter((k) => k.error || k.endedOnError).length)],
    );
  }
  const cache = s.tokensIn ? s.cacheRead / s.tokensIn : 0;
  const [copied, copy] = useCopy();
  const link = () => {
    const u = new URL(window.location.href);
    u.searchParams.set("step", s.id);
    return u.toString();
  };

  return (
    <aside role="dialog" aria-label={`Step ${s.label}`} className="flex max-h-[calc(min(640px,70vh)+30px)] w-[min(420px,40%)] flex-none flex-col border-l border-border bg-card">
      <div className="flex items-center gap-2.5 border-b border-border px-4 py-3">
        <span className="grid h-8 w-8 flex-none place-items-center rounded-lg" style={{ background: `color-mix(in srgb, ${bad ? "hsl(var(--destructive))" : color} 18%, transparent)`, color: bad ? "hsl(var(--destructive))" : color }}>
          <C className="h-4 w-4" aria-hidden />
        </span>
        <div className="min-w-0">
          <div className="truncate text-[15px] font-semibold leading-5">{s.label}</div>
          {s.detail && <div className="truncate text-xs text-muted-foreground">{s.detail}</div>}
        </div>
        <span className="flex-none whitespace-nowrap rounded-full px-2 text-xs font-medium" style={{ color: pc, background: `color-mix(in srgb, ${pc} 16%, transparent)` }}>{label}</span>
        <button type="button" onClick={onClose} aria-label="Close" className="ml-auto grid h-7 w-7 flex-none place-items-center rounded-md text-muted-foreground hover:bg-muted hover:text-foreground">
          <X className="h-4 w-4" />
        </button>
      </div>
      <div className="min-h-0 flex-1 overflow-y-auto px-4 pb-4">
      <div className="my-3 grid grid-cols-3 gap-x-3 gap-y-3 rounded-lg bg-muted/60 px-3 py-3">
        {cells.map(([k, v]) => (
          <div key={k} className="min-w-0">
            <div className="text-xs text-muted-foreground">{k}</div>
            <div className="truncate text-sm font-medium tabular-nums">{v}</div>
          </div>
        ))}
        {s.kind === "model" && (
          <div className="col-span-3">
            <div className="text-xs text-muted-foreground">Input: {Math.round(cache * 100)}% read from cache, {tok(s.cacheWrite)} written to it, {tok(freshInput(s))} sent fresh</div>
            <div className="mt-1.5 flex h-[5px] overflow-hidden rounded-full bg-border">
              <i className="block h-full" style={{ width: `${s.tokensIn ? (s.cacheRead / s.tokensIn) * 100 : 0}%`, background: "hsl(var(--chart-2))" }} />
              <i className="block h-full" style={{ width: `${s.tokensIn ? (s.cacheWrite / s.tokensIn) * 100 : 0}%`, background: "hsl(var(--chart-3))" }} />
              <i className="block h-full" style={{ width: `${s.tokensIn ? (freshInput(s) / s.tokensIn) * 100 : 0}%`, background: "hsl(var(--chart-1))" }} />
            </div>
          </div>
        )}
      </div>
      {(s.error || s.endedOnError || s.events.some((e) => e.name === "exception" || e.name === "turn.interrupted")) && (
        <Section title="Why it failed">
          <FailureDetails step={s} />
        </Section>
      )}
      {s.kind === "model" && (
        <Section title="Conversation">
          <CallContent traceId={trace.id} spanId={s.id} defaultOpen />
        </Section>
      )}
      {(s.kind === "tool" || s.kind === "handoff") && (
        <Section title="Arguments and result">
          <ToolExchange trace={trace} step={s} defaultOpen />
        </Section>
      )}
      {s.kind === "agent" && (
        <Section title="Conversation">
          <AgentExchange trace={trace} step={s} />
        </Section>
      )}
      {reportOf(s) && (
        <Section title="Problem reported by the agent">
          <ProblemReportDetails report={reportOf(s)!} />
        </Section>
      )}
      {(s.kind === "agent" || s.kind === "handoff") && reportsUnder(s).length > 0 && (
        <Section title={`Problems reported (${reportsUnder(s).length})`}>
          <ReportedProblems step={s} trace={trace} onOpen={onOpen} />
        </Section>
      )}
      {toolContext && (
        <Section title="Context">
          <ContextFlow before={toolContext.before} after={toolContext.after} />
          <p className="mt-1.5 text-[13px] text-muted-foreground" title="Input tokens of the next model call, as the provider counted them, compared with the call before">
            {toolContext.groupAdded < 0 ? <>{tok(-toolContext.groupAdded)} fewer input tokens on the next model call: earlier messages were trimmed</> : <>+{tok(toolContext.groupAdded)} input tokens on the next model call</>}
            {toolContext.group > 1 && <>, shared by {toolContext.group} tools</>}
          </p>
        </Section>
      )}
      {modelContext && modelContext.tokens > 0 && (
        <Section title="Context">
          <ContextFlow before={modelContext.tokens - modelContext.added} after={modelContext.tokens} />
          <p className="mt-1.5 text-[13px] text-muted-foreground">
            {modelContext.added === 0 && modelContext.tools.length === 0 ? "The agent's first call." : modelContext.added < 0 ? <>{tok(-modelContext.added)} fewer than the previous call, after a compaction or a summary</> : <>+{tok(modelContext.added)} since the previous call{modelContext.tools.length > 0 && <>, from {modelContext.tools.length} {modelContext.tools.length === 1 ? "tool result" : "tool results"}</>}</>}
          </p>
          {modelContext.tools.length > 0 && (
            <ul className="mt-1.5 flex flex-wrap gap-1">
              {modelContext.tools.map((id) => {
                const t = trace.steps.get(id);
                return t ? <li key={id}><button type="button" onClick={() => onOpen?.(id)} className={cn("rounded-md border px-1.5 py-0.5 font-mono text-xs hover:bg-muted", t.error ? "border-destructive/40 text-destructive" : "border-border text-muted-foreground")}>{t.label}</button></li> : null;
              })}
            </ul>
          )}
        </Section>
      )}
      {(s.kind === "agent" || s.kind === "handoff") && failedUnder(s).length > 0 && (
        <Section title={`Failed steps (${failedUnder(s).length})`}>
          <FailedSteps step={s} trace={trace} onOpen={onOpen} />
        </Section>
      )}
      {s.kind === "model" && (
        <Section title="What changed since the previous call">
          <ContextDiff trace={trace} step={s} />
        </Section>
      )}
      {s.kind === "model" && promptParts(s.attributes["gateway.context"]) && (
        <Section title="Prompt">
          <PromptParts parts={promptParts(s.attributes["gateway.context"])!} />
        </Section>
      )}
      {parent && (
        <Section title={s.kind === "agent" ? "Started by" : "Agent"}>{parent.kind === "handoff" ? `${parent.label} (${trace.steps.get(parent.parentId ?? "")?.label ?? ""})` : parent.label}</Section>
      )}
      {s.events.length > 0 && (
        <Section title="Runtime events">
          <ul className="space-y-1">
            {s.events.map((e, n) => {
              const m = markOf(e.name, e.attributes);
              const num = (suffix: string) => Object.entries(e.attributes).find(([k]) => k.endsWith(suffix))?.[1];
              const facts =
                e.name === "context measured"
                  ? `${tok(Number(num("context.tokens") ?? 0))} of ${tok(Number(num("context.limit") ?? 0))} · ${Math.round(Number(num("context.pressure") ?? 0) * 100)}%`
                  : e.name === "context compacted"
                    ? `${tok(Number(num("compact.tokens_before") ?? 0))} → ${tok(Number(num("compact.tokens_after") ?? 0))}, ${num("compact.messages_dropped") ?? 0} messages dropped${num("compact.reason") ? ` · ${compactionReason(String(num("compact.reason")))}, ${tok(Number(num("compact.measured_tokens") ?? 0))} measured for a trigger of ${tok(Number(num("compact.trigger_tokens") ?? 0))}` : ""}`
                    : e.name === "summary prepared" || e.name === "segment summarized"
                      ? `${tok(Number(num("summary.input_tokens") ?? 0))} tokens read`
                      : e.name.startsWith("approval")
                        ? [num("approval.tool"), num("approval.wait_ms") != null ? `waited ${dur(Number(num("approval.wait_ms")))}` : "", num("approval.reason")].filter(Boolean).join(" · ")
                        : String(num("retry.code") ?? num("exception.message") ?? "");
              return (
                <li key={n} className="flex items-baseline gap-2 text-[12.5px]">
                  <i className="inline-block h-2 w-2 flex-none translate-y-[-1px] rotate-45 rounded-[1px]" style={{ background: m?.color ?? "hsl(var(--muted-foreground))" }} />
                  <span className="flex-none font-mono text-xs text-muted-foreground">+{dur(e.at)}</span>
                  <span className="min-w-0"><span className="font-medium">{m?.label ?? e.name.charAt(0).toUpperCase() + e.name.slice(1)}</span>{facts && <span className="text-muted-foreground"> · {facts}</span>}</span>
                </li>
              );
            })}
          </ul>
        </Section>
      )}
      <details className="group mt-2.5 rounded-md border border-border">
        <summary className="flex cursor-pointer list-none items-center gap-1.5 px-2.5 py-1.5 text-[12px] text-muted-foreground hover:text-foreground">
          <ChevronRight className="h-3 w-3 transition-transform group-open:rotate-90" />
          All attributes
          <span className="ml-auto font-mono text-xs">{Object.keys(s.attributes).length}</span>
        </summary>
        <dl className="max-h-56 overflow-y-auto border-t border-border px-2.5 py-1.5 font-mono text-xs">
          {Object.entries(s.attributes)
            .sort(([a], [b]) => a.localeCompare(b))
            .map(([k, v]) => (
              <div key={k} className="grid grid-cols-[minmax(0,42%)_minmax(0,1fr)] gap-2 py-0.5">
                <dt className="truncate text-muted-foreground" title={k}>{k}</dt>
                <dd className="break-all">{typeof v === "string" ? v : JSON.stringify(v)}</dd>
              </div>
            ))}
        </dl>
      </details>
      <div className="mt-2.5 flex gap-1.5">
        <button type="button" onClick={() => copy("link", link())} className="inline-flex h-7 items-center gap-1.5 rounded-md border border-border px-2 text-[12px] hover:bg-muted">
          {copied === "link" ? <Check className="h-3 w-3" /> : <Link2 className="h-3 w-3" />} {copied === "link" ? "Copied" : "Copy link"}
        </button>
        <button type="button" onClick={() => copy("json", JSON.stringify({ id: s.id, kind: s.kind, label: s.label, detail: s.detail, start_ms: s.start, end_ms: s.end, cost_usd: s.cost, attributes: s.attributes }, null, 2))} className="inline-flex h-7 items-center gap-1.5 rounded-md border border-border px-2 text-[12px] hover:bg-muted">
          {copied === "json" ? <Check className="h-3 w-3" /> : <Copy className="h-3 w-3" />} {copied === "json" ? "Copied" : "Copy as JSON"}
        </button>
      </div>
      </div>
    </aside>
  );
}

function ContextFlow({ before, after }: { before: number; after: number }) {
  const top = Math.max(before, after, 1);
  return (
    <div className="space-y-1 text-xs text-muted-foreground">
      {[["before", before], ["after", after]].map(([label, v]) => (
        <div key={label as string} className="flex items-center gap-2">
          <span className="w-12 whitespace-nowrap">{label}</span>
          <span className="h-1.5 flex-1 overflow-hidden rounded-full bg-muted"><i className="block h-full rounded-full bg-info/80" style={{ width: `${((v as number) / top) * 100}%` }} /></span>
          <span className="w-12 text-right tabular-nums text-foreground">{tok(v as number)}</span>
        </div>
      ))}
    </div>
  );
}

function Section({ title, children, mono, muted }: { title: string; children: React.ReactNode; mono?: boolean; muted?: boolean }) {
  return (
    <div className="mt-4">
      <div className="mb-1.5 text-xs font-medium text-muted-foreground">{title}</div>
      <div className={cn("break-words text-[13px]", mono && "font-mono text-xs", muted && "italic text-muted-foreground")}>{children}</div>
    </div>
  );
}
