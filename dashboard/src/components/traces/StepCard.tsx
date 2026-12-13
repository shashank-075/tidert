import { useEffect, useLayoutEffect, useRef, useState } from "react";
import { Bot, Check, ChevronRight, Copy, GitFork, Link2, Sparkles, Wrench, X } from "lucide-react";
import { cn } from "@/lib/utils";
import type { Step, Trace } from "@/lib/traces/tree";
import { dur, markOf, tok, usd } from "@/lib/traces/format";
import { freshInput, parseToolError } from "@/lib/traces/insights";
import { CallContent } from "./CallContent";
import { ContextDiff, ToolExchange } from "./WhatTheAgentSaw";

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

type Props = { step: Step; trace: Trace; color: string; anchor: DOMRect; running: boolean; onClose: () => void };

function status(s: Step, running: boolean): [string, string] {
  if (running) return ["Running", "hsl(var(--muted-foreground))"];
  if (s.endedOnError) return ["Ended on an error", "hsl(var(--destructive))"];
  if (s.error) return ["Failed", "hsl(var(--destructive))"];
  if (s.retry) return ["Succeeded after a failure", "#b07cff"];
  return ["Done", "hsl(var(--primary))"];
}

export function StepCard({ step: s, trace, color, anchor, running, onClose }: Props) {
  const ref = useRef<HTMLDivElement>(null);
  const [pos, setPos] = useState({ left: anchor.left, top: anchor.bottom + 8 });

  useLayoutEffect(() => {
    const el = ref.current;
    if (!el) return;
    const r = el.getBoundingClientRect();
    const left = Math.min(Math.max(12, anchor.left), window.innerWidth - r.width - 12);
    let top = anchor.bottom + 8;
    if (top + r.height > window.innerHeight - 12) top = Math.max(12, anchor.top - r.height - 8);
    setPos({ left, top });
  }, [anchor, s.id]);

  useEffect(() => {
    const away = (e: MouseEvent) => {
      if (ref.current && !ref.current.contains(e.target as Node) && !(e.target as HTMLElement).closest?.("[role=treeitem]")) onClose();
    };
    document.addEventListener("mousedown", away);
    return () => document.removeEventListener("mousedown", away);
  }, [onClose]);

  const bad = s.error || s.endedOnError;
  const [label, pc] = status(s, running);
  const C = s.kind === "agent" ? Bot : s.kind === "model" ? Sparkles : s.kind === "handoff" ? GitFork : Wrench;
  const parent = s.parentId ? trace.steps.get(s.parentId) : undefined;
  const cells: [string, string][] = [
    ["Duration", dur(s.end - s.start)],
    ["Started", `+${dur(s.start)}`],
    ["Cost", usd(s.kind === "model" ? s.cost : s.total)],
  ];
  if (s.kind === "model") {
    const secs = (s.end - s.start) / 1000;
    const attempts = Number(s.attributes["gateway.attempts"] ?? 1);
    const upstream = Number(s.attributes["gateway.cost.upstream_usd"] ?? NaN);
    cells.push(
      ["Tokens in", tok(s.tokensIn)],
      ["Tokens out", tok(s.tokensOut)],
      ["Speed", secs > 0 && s.tokensOut > 0 ? `${Math.round(s.tokensOut / secs)} tok/s` : "—"],
      ["Provider", s.provider || "—"],
      ["Attempts", attempts > 1 ? `${attempts} (failover)` : "1"],
      ["Provider cost", Number.isFinite(upstream) ? usd(upstream) : "—"],
    );
    const a = s.attributes;
    const finish = String(a["gen_ai.response.finish_reasons"] ?? "");
    const first = Number(a["gateway.first_token_ms"] ?? 0);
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
  const err = s.statusMessage && (s.error || s.endedOnError) ? parseToolError(s.statusMessage) : null;
  const link = () => {
    const u = new URL(window.location.href);
    u.searchParams.set("step", s.id);
    return u.toString();
  };

  return (
    <div ref={ref} role="dialog" aria-label={`Step ${s.label}`} className="fixed z-50 max-h-[min(560px,calc(100vh-24px))] w-[min(380px,calc(100vw-24px))] overflow-y-auto rounded-xl border border-border bg-card p-3 shadow-2xl" style={pos}>
      <div className="flex items-center gap-2">
        <span className="grid h-[30px] w-[30px] flex-none place-items-center rounded-lg border border-border" style={{ background: `color-mix(in srgb, ${bad ? "hsl(var(--destructive))" : color} 18%, transparent)`, color: bad ? "hsl(var(--destructive))" : color }}>
          <C className="h-4 w-4" aria-hidden />
        </span>
        <div className="min-w-0">
          <div className="truncate text-sm font-semibold">{s.label}</div>
          {s.detail && <div className="truncate text-xs text-muted-foreground">{s.detail}</div>}
        </div>
        <span className="flex-none whitespace-nowrap rounded-full px-2 text-[11.5px] font-medium" style={{ color: pc, background: `color-mix(in srgb, ${pc} 16%, transparent)` }}>{label}</span>
        <button type="button" onClick={onClose} aria-label="Close" className="ml-auto grid h-[26px] w-[26px] flex-none place-items-center rounded-full border border-border text-muted-foreground hover:bg-muted">
          <X className="h-3 w-3" />
        </button>
      </div>
      <div className="my-2.5 grid grid-cols-3 gap-x-2 gap-y-2.5 rounded-lg bg-muted/60 px-3 py-2.5">
        {cells.map(([k, v]) => (
          <div key={k} className="min-w-0">
            <div className="text-[11.5px] text-muted-foreground">{k}</div>
            <div className="truncate text-[13.5px] font-medium tabular-nums">{v}</div>
          </div>
        ))}
        {s.kind === "model" && (
          <div className="col-span-3">
            <div className="text-[11.5px] text-muted-foreground">Input: {Math.round(cache * 100)}% read from cache, {tok(s.cacheWrite)} written to it, {tok(freshInput(s))} sent fresh</div>
            <div className="mt-1.5 flex h-[5px] overflow-hidden rounded-full bg-border">
              <i className="block h-full" style={{ width: `${s.tokensIn ? (s.cacheRead / s.tokensIn) * 100 : 0}%`, background: "#3ecf8e" }} />
              <i className="block h-full" style={{ width: `${s.tokensIn ? (s.cacheWrite / s.tokensIn) * 100 : 0}%`, background: "#f5a524" }} />
              <i className="block h-full" style={{ width: `${s.tokensIn ? (freshInput(s) / s.tokensIn) * 100 : 0}%`, background: "#7c8cff" }} />
            </div>
          </div>
        )}
      </div>
      {parent && (
        <Section title={s.kind === "agent" ? "Started by" : "Agent"}>{parent.kind === "handoff" ? `${parent.label} (${trace.steps.get(parent.parentId ?? "")?.label ?? ""})` : parent.label}</Section>
      )}
      {s.kind === "tool" && <Section title="Tool" mono>{s.detail}</Section>}
      {err && (
        <Section title="Error">
          <div className="rounded-md border border-destructive/30 bg-destructive/10 px-2.5 py-2">
            {err.code && <span className="mb-1 inline-block rounded border border-destructive/40 px-1.5 font-mono text-[11px] text-destructive">{err.code}</span>}
            <p className="whitespace-pre-wrap text-[13px] text-destructive">{err.message}</p>
          </div>
        </Section>
      )}
      {s.kind === "model" && (
        <Section title="Input and output">
          <CallContent traceId={trace.id} spanId={s.id} />
        </Section>
      )}
      {s.kind === "model" && (
        <Section title="What changed since the previous call">
          <ContextDiff trace={trace} step={s} />
        </Section>
      )}
      {(s.kind === "tool" || s.kind === "handoff") && (
        <Section title="Arguments and result">
          <ToolExchange trace={trace} step={s} />
        </Section>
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
                    ? `${tok(Number(num("compact.tokens_before") ?? 0))} → ${tok(Number(num("compact.tokens_after") ?? 0))}, ${num("compact.messages_dropped") ?? 0} messages dropped`
                    : e.name === "summary prepared" || e.name === "segment summarized"
                      ? `${tok(Number(num("summary.input_tokens") ?? 0))} tokens read`
                      : e.name.startsWith("approval")
                        ? [num("approval.tool"), num("approval.wait_ms") != null ? `waited ${dur(Number(num("approval.wait_ms")))}` : "", num("approval.reason")].filter(Boolean).join(" · ")
                        : String(num("retry.code") ?? num("exception.message") ?? "");
              return (
                <li key={n} className="flex items-baseline gap-2 text-[12.5px]">
                  <i className="inline-block h-2 w-2 flex-none translate-y-[-1px] rotate-45 rounded-[1px]" style={{ background: m?.color ?? "hsl(var(--muted-foreground))" }} />
                  <span className="flex-none font-mono text-[11px] text-muted-foreground">+{dur(e.at)}</span>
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
          <span className="ml-auto font-mono text-[11px]">{Object.keys(s.attributes).length}</span>
        </summary>
        <dl className="max-h-56 overflow-y-auto border-t border-border px-2.5 py-1.5 font-mono text-[11.5px]">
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
  );
}

function Section({ title, children, mono, muted }: { title: string; children: React.ReactNode; mono?: boolean; muted?: boolean }) {
  return (
    <div className="mt-2">
      <div className="mb-0.5 text-[11.5px] text-muted-foreground">{title}</div>
      <div className={cn("break-words text-[13px]", mono && "font-mono text-[12.5px]", muted && "italic text-muted-foreground")}>{children}</div>
    </div>
  );
}
