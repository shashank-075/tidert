import { useLayoutEffect, useRef, useState } from "react";
import { cn } from "@/lib/utils";
import { Link } from "react-router-dom";
import { AlertTriangle, CheckCircle2, Info } from "lucide-react";
import type { SessionAnalysis as Analysis, UsageEvent } from "@/lib/api/usage";
import { dur, tok, usd } from "@/lib/traces/format";
import { explain, type Explained } from "@/lib/traces/explain";

const ROLE_LABEL: Record<string, string> = {
  worker: "Answers",
  coordinator: "Coordinator",
  specialist: "Sub-agents",
  compaction: "Summaries kept for compaction",
  session_title: "Session title",
};
const ROLE_COLOR: Record<string, string> = { worker: "hsl(var(--chart-1))", coordinator: "hsl(var(--chart-1))", specialist: "hsl(var(--chart-4))", compaction: "hsl(var(--chart-3))", session_title: "#5aa9ff" };
const roleLabel = (r: string) => ROLE_LABEL[r] ?? r;
const roleColor = (r: string) => ROLE_COLOR[r] ?? "hsl(var(--chart-5))";
const pct = (v: number) => `${Math.round(v * 100)}%`;
const n = (v: number | string | undefined) => (typeof v === "number" ? v : Number(v ?? 0));

export function SessionAnalysis({ analysis: a, events }: { analysis: Analysis; events: UsageEvent[] }) {
  if (!a || a.cost_usd <= 0) return null;
  const bg = a.by_role.filter((r) => r.background).reduce((s, r) => s + r.cost_usd, 0);
  const notes = a.signals.map((s) => explain(s, a)).filter(Boolean) as Explained[];
  const unused = a.signals.find((s) => s.kind === "background_cost" && n(s.values.peak_share) > 0 && n(s.values.peak_share) < 0.95);
  const maxTurn = Math.max(...a.turns.map((t) => t.cost_usd + t.background_cost_usd), 0.000001);
  const perTurn = new Map<string, { compactions: number; empty: number; summaries: number }>();
  for (const r of a.runtime_events ?? []) {
    const c = perTurn.get(r.trace_id) ?? { compactions: 0, empty: 0, summaries: 0 };
    if (r.name === "context compacted") {
      c.compactions++;
      if (r.values["compact.tokens_freed"] === 0) c.empty++;
    }
    if (r.name === "summary prepared" || r.name === "segment summarized") c.summaries++;
    perTurn.set(r.trace_id, c);
  }

  return (
    <div className="mb-6 grid gap-4">
      <section className="overflow-hidden rounded-xl border border-border bg-card">
        <header className="flex flex-wrap items-baseline gap-x-3 gap-y-1 border-b border-border px-4 py-3">
          <h3 className="text-sm font-semibold">Why this session cost {usd(a.cost_usd)}</h3>
          <p className="text-xs text-muted-foreground">From every model call of the session and its traces</p>
        </header>
        <div className="grid lg:grid-cols-[minmax(0,1.1fr)_minmax(0,1fr)]">
          <div className="grid content-start gap-3 border-b border-border p-4 lg:border-b-0 lg:border-r">
            <div className="flex flex-wrap items-baseline gap-2">
              <span className="text-3xl font-semibold tabular-nums tracking-tight">{pct(bg / a.cost_usd)}</span>
              <span className="text-muted-foreground">of the cost comes from background calls</span>
            </div>
            <div className="flex h-3.5 overflow-hidden rounded-full bg-muted" role="img" aria-label="Cost by kind of call">
              {a.by_role.map((r) => <i key={r.role} className="block h-full" style={{ width: `${(r.cost_usd / a.cost_usd) * 100}%`, background: roleColor(r.role) }} />)}
            </div>
            <div className="grid gap-1.5 text-[13px]">
              {a.by_role.map((r) => (
                <div key={r.role} className="grid grid-cols-[12px_minmax(0,1fr)_auto_auto_auto] items-center gap-2.5">
                  <i className="h-2.5 w-2.5 rounded-sm" style={{ background: roleColor(r.role) }} />
                  <span className="truncate">{roleLabel(r.role)}</span>
                  <span className="text-xs tabular-nums text-muted-foreground">{r.calls} calls</span>
                  <span className="w-10 text-right text-xs tabular-nums text-muted-foreground">{pct(r.cost_usd / a.cost_usd)}</span>
                  <span className="w-16 text-right font-medium tabular-nums">{usd(r.cost_usd)}</span>
                </div>
              ))}
            </div>
            {unused && (
              <div className="mt-1 rounded-xl border border-success/30 bg-success/10 p-3">
                <div className="text-xs text-muted-foreground">If summaries were prepared only when needed</div>
                <div className="mt-1 text-2xl font-semibold tabular-nums tracking-tight">
                  {usd(a.cost_usd - n(unused.values.cost_usd))}
                  <span className="ml-2 text-sm text-success">−{pct(n(unused.values.share))}</span>
                </div>
                <p className="mt-1 text-xs text-muted-foreground">Same session, same answers: the context never came near the compaction threshold, so these summaries were never used.</p>
              </div>
            )}
          </div>
          <ul className="grid content-start px-3 py-2">
            {notes.map((x, i) => {
              const C = x.tone === "good" ? CheckCircle2 : x.tone === "info" ? Info : AlertTriangle;
              const color = x.tone === "good" ? "text-success" : x.tone === "info" ? "text-info" : x.tone === "warn" ? "text-warning" : "text-warning";
              return (
                <li key={i} className="grid grid-cols-[20px_minmax(0,1fr)] gap-2.5 border-b border-border px-1.5 py-2.5 last:border-b-0">
                  <C className={`mt-0.5 h-4 w-4 ${color}`} aria-hidden />
                  <div>
                    <div className="text-[13.5px] font-semibold leading-snug">{x.title}</div>
                    <p className="mt-0.5 text-[13px] text-muted-foreground">{x.body}</p>
                    {x.fix && (
                      <p className="mt-1 text-[12.5px]">
                        <span className="text-muted-foreground">To do: </span>
                        {x.trace ? <Link to={`/traces/${x.trace}`} className="text-primary hover:underline">{x.fix}</Link> : x.fix}
                      </p>
                    )}
                  </div>
                </li>
              );
            })}
          </ul>
        </div>
      </section>

      <ContextChart analysis={a} events={events} />

      {a.turns.length > 0 && (
        <section className="overflow-hidden rounded-xl border border-border bg-card">
          <header className="flex flex-wrap items-baseline gap-x-3 border-b border-border px-4 py-3">
            <h3 className="text-sm font-semibold">Cost per message</h3>
            <p className="text-xs text-muted-foreground">Answers and the background calls made after each message; a click opens the message's trace</p>
          </header>
          <ol>
            {a.turns.map((t, i) => (
              <li key={t.trace_id}>
                <Link to={`/traces/${t.trace_id}`} className="grid grid-cols-[96px_minmax(0,1fr)_70px_64px] items-center gap-3 border-b border-border px-4 py-2.5 hover:bg-muted/40 sm:grid-cols-[110px_minmax(0,1fr)_76px_70px_76px_64px]">
                  <span className="flex items-center gap-1.5 text-sm font-medium">
                    Message {i + 1}
                    {(perTurn.get(t.trace_id)?.compactions ?? 0) > 0 && (
                      <span
                        title={`${perTurn.get(t.trace_id)!.compactions} compaction(s)${perTurn.get(t.trace_id)!.empty ? `, ${perTurn.get(t.trace_id)!.empty} freed nothing` : ""}`}
                        className={cn("inline-block h-2 w-2 rotate-45 rounded-[1px]", perTurn.get(t.trace_id)!.empty ? "bg-destructive" : "bg-chart-3")}
                      />
                    )}
                  </span>
                  <span className="flex h-3 overflow-hidden rounded-md bg-muted/60" aria-hidden>
                    <i style={{ width: `${(t.cost_usd / maxTurn) * 100}%`, background: roleColor("worker") }} />
                    <i style={{ width: `${(t.background_cost_usd / maxTurn) * 100}%`, background: roleColor("compaction") }} />
                  </span>
                  <span className="text-right text-sm tabular-nums">{usd(t.cost_usd + t.background_cost_usd)}</span>
                  <span className="text-right text-sm tabular-nums">
                    {t.calls}
                    {t.background_calls > 0 && <span className="text-warning"> +{t.background_calls}</span>}
                  </span>
                  <span className="hidden text-right text-sm tabular-nums sm:block">{tok(t.peak_prompt_tokens)}</span>
                  <span className="hidden text-right text-sm tabular-nums text-muted-foreground sm:block">{dur(new Date(t.end).getTime() - new Date(t.start).getTime())}</span>
                </Link>
              </li>
            ))}
          </ol>
        </section>
      )}
    </div>
  );
}

function ContextChart({ analysis: a, events }: { analysis: Analysis; events: UsageEvent[] }) {
  const ref = useRef<SVGSVGElement>(null);
  const [w, setW] = useState(800);
  const [tip, setTip] = useState<{ x: number; y: number; e: UsageEvent } | null>(null);
  useLayoutEffect(() => {
    const el = ref.current;
    if (!el) return;
    const ro = new ResizeObserver(() => setW(el.clientWidth || 800));
    ro.observe(el);
    return () => ro.disconnect();
  }, []);
  const pts = events.filter((e) => e.ts && e.prompt_tokens > 0);
  if (pts.length < 2) return null;
  const t = (e: UsageEvent) => new Date(e.ts!).getTime();
  const t0 = Math.min(...pts.map(t)), t1 = Math.max(...pts.map(t));
  const top = Math.max(a.window_tokens || 0, ...pts.map((e) => e.prompt_tokens)) * 1.05;
  const H = 260, m = { l: 46, r: 12, t: 12, b: 22 };
  const X = (v: number) => m.l + ((v - t0) / (t1 - t0 || 1)) * (w - m.l - m.r);
  const Y = (v: number) => H - m.b - (v / top) * (H - m.t - m.b);
  const bgRole = (e: UsageEvent) => e.agent_role === "compaction" || e.agent_role === "session_title";
  const fg = pts.filter((e) => !bgRole(e));
  const bg = pts.filter(bgRole);
  const ticks = [0, 0.25, 0.5, 0.75].map((f) => Math.round((top * f) / 1000) * 1000);
  const rt = (a.runtime_events ?? []).map((r) => ({ ...r, t: new Date(r.at).getTime() })).filter((r) => r.t >= t0 && r.t <= t1);
  const measured = rt.filter((r) => r.name === "context measured" && (r.values["context.tokens"] ?? 0) > 0);
  const compactions = rt.filter((r) => r.name === "context compacted");
  return (
    <section className="overflow-hidden rounded-xl border border-border bg-card">
      <header className="flex flex-wrap items-center gap-x-4 gap-y-1 border-b border-border px-4 py-3">
        <h3 className="text-sm font-semibold">Context sent on each call</h3>
        <div className="ml-auto flex flex-wrap gap-3 text-xs text-muted-foreground">
          <span className="inline-flex items-center gap-1.5"><i className="h-[3px] w-3 rounded-md" style={{ background: roleColor("worker") }} />Answer call</span>
          <span className="inline-flex items-center gap-1.5"><i className="h-2 w-2 rotate-45 rounded-[2px]" style={{ background: roleColor("compaction") }} />Background call</span>
          {measured.length > 0 && <span className="inline-flex items-center gap-1.5"><i className="h-[2px] w-3 rounded-md bg-foreground/70" />Counted by the runtime</span>}
          {compactions.length > 0 && <span className="inline-flex items-center gap-1.5"><i className="h-3 w-[2px] rounded-md bg-chart-3" />Compaction</span>}
          {a.window_tokens > 0 && <span className="inline-flex items-center gap-1.5"><i className="h-0 w-3 border-t border-dashed border-destructive" />Model window</span>}
        </div>
      </header>
      <div className="relative px-1.5 py-2">
        <svg ref={ref} viewBox={`0 0 ${w} ${H}`} className="block h-[260px] w-full" role="img" aria-label="Tokens sent on each model call over the session, with background calls and the model's window" onMouseLeave={() => setTip(null)}>
          {ticks.map((v) => (
            <g key={v}>
              <line x1={m.l} x2={w - m.r} y1={Y(v)} y2={Y(v)} stroke="hsl(var(--border))" />
              <text x={m.l - 8} y={Y(v) + 4} textAnchor="end" className="fill-muted-foreground text-xs">{tok(v)}</text>
            </g>
          ))}
          {a.window_tokens > 0 && (
            <g>
              <line x1={m.l} x2={w - m.r} y1={Y(a.window_tokens)} y2={Y(a.window_tokens)} stroke="hsl(var(--destructive))" strokeDasharray="4 4" opacity={0.8} />
              <text x={w - m.r} y={Y(a.window_tokens) - 6} textAnchor="end" className="fill-destructive text-xs">window {tok(a.window_tokens)}</text>
            </g>
          )}
          {compactions.map((c, i) => (
            <line key={`c${i}`} x1={X(c.t)} x2={X(c.t)} y1={m.t} y2={H - m.b} stroke={c.values["compact.tokens_freed"] === 0 ? "hsl(var(--destructive))" : "hsl(var(--chart-3))"} strokeWidth={1.5} opacity={0.75}>
              <title>{c.values["compact.tokens_freed"] === 0 ? "Compaction freed nothing" : `Compaction freed ${tok(c.values["compact.tokens_freed"] ?? 0)}`}</title>
            </line>
          ))}
          {measured.length > 1 && (
            <polyline fill="none" stroke="hsl(var(--foreground))" strokeOpacity={0.6} strokeWidth={1.25} strokeDasharray="3 3" points={measured.map((r) => `${X(r.t).toFixed(1)},${Y(Math.min(r.values["context.tokens"], top)).toFixed(1)}`).join(" ")} />
          )}
          <polyline fill="none" stroke={roleColor("worker")} strokeWidth={2} strokeLinejoin="round" points={fg.map((e) => `${X(t(e)).toFixed(1)},${Y(e.prompt_tokens).toFixed(1)}`).join(" ")} />
          {fg.map((e) => (
            <circle key={e.id} cx={X(t(e))} cy={Y(e.prompt_tokens)} r={3.5} fill="hsl(var(--card))" stroke={roleColor("worker")} strokeWidth={2} onMouseEnter={() => setTip({ x: X(t(e)), y: Y(e.prompt_tokens), e })} />
          ))}
          {bg.map((e) => {
            const x = X(t(e)), y = Y(e.prompt_tokens);
            return <rect key={e.id} x={x - 5} y={y - 5} width={10} height={10} transform={`rotate(45 ${x} ${y})`} fill={roleColor(e.agent_role ?? "compaction")} onMouseEnter={() => setTip({ x, y, e })} />;
          })}
        </svg>
        {tip && (
          <div className="pointer-events-none absolute z-10 max-w-[240px] rounded-xl border border-border bg-card px-2.5 py-2 text-xs shadow-xl" style={{ left: Math.min(tip.x + 14, w - 250), top: Math.max(4, tip.y - 70) }}>
            <div className="font-semibold">{roleLabel(tip.e.agent_role || "worker")}</div>
            <div className="tabular-nums text-muted-foreground">In {tok(tip.e.prompt_tokens)} · cache {pct(tip.e.prompt_tokens ? (tip.e.cache_read_tokens ?? 0) / tip.e.prompt_tokens : 0)}</div>
            <div className="tabular-nums text-muted-foreground">Out {tok(tip.e.completion_tokens)} · {usd(tip.e.cost_usd)} · {dur(tip.e.latency_ms ?? 0)}</div>
          </div>
        )}
      </div>
    </section>
  );
}
