import { AlertTriangle, CheckCircle2, Info, XCircle } from "lucide-react";
import { CartesianGrid, ReferenceLine, ResponsiveContainer, Scatter, ScatterChart, Tooltip, XAxis, YAxis, ZAxis } from "recharts";
import { TabbedCard, TabCount } from "@/components/admin/TabbedCard";
import { useTraceFeedback } from "@/lib/api/feedback";
import { TraceFeedback } from "./TraceFeedback";
import { cn } from "@/lib/utils";
import { agentColor, dur, tok, usd } from "@/lib/traces/format";
import { agentOf, contextSeries, costByAgent, costByModel, errorGroups, eventValue, moneyMix, runtimeEvents, tokenMix, type Insight, type PriceBook, type Windows } from "@/lib/traces/insights";
import type { Trace } from "@/lib/traces/tree";

const TONE = {
  bad: { icon: XCircle, cls: "border-destructive/40 bg-destructive/[0.06]", ic: "text-destructive" },
  warn: { icon: AlertTriangle, cls: "border-warning/40 bg-warning/[0.06]", ic: "text-warning" },
  info: { icon: Info, cls: "border-border bg-card", ic: "text-muted-foreground" },
  good: { icon: CheckCircle2, cls: "border-success/30 bg-success/[0.05]", ic: "text-success" },
} as const;

export function InsightStrip({ items, onFocus, onErrors }: { items: Insight[]; onFocus: (id: string) => void; onErrors: () => void }) {
  if (!items.length) return null;
  return (
    <ul aria-label="What happened" className="mb-3 flex flex-wrap gap-1.5">
      {items.map((it, i) => {
        const t = TONE[it.tone];
        const act = it.filter === "errors" ? onErrors : it.stepId ? () => onFocus(it.stepId!) : undefined;
        const cls = cn("inline-flex max-w-full items-center gap-1.5 rounded-full border px-2.5 py-1 text-[13px]", t.cls, act && "transition-colors hover:bg-muted/50");
        const body = (
          <>
            <t.icon className={cn("h-3.5 w-3.5 flex-none", t.ic)} aria-hidden />
            <span className="truncate">{it.title}</span>
          </>
        );
        return (
          <li key={i} className="max-w-full" title={it.detail}>
            {act ? <button type="button" onClick={act} className={cls}>{body}</button> : <span className={cls}>{body}</span>}
          </li>
        );
      })}
    </ul>
  );
}

function Bars({ title, rows, total }: { title: string; rows: { key: string; label: string; value: number; note: string; color?: string }[]; total: number }) {
  return (
    <div>
      <div className="mb-2 text-sm font-medium">{title}</div>
      <ul className="space-y-2.5">
        {rows.map((r) => (
          <li key={r.key}>
            <div className="flex items-baseline justify-between gap-2 text-sm">
              <span className="flex min-w-0 items-center gap-2">
                {r.color && <i className="inline-block h-2 w-2 flex-none rounded-full" style={{ background: r.color }} />}
                <span className="truncate">{r.label}</span>
              </span>
              <span className="tabular-nums">{usd(r.value)}</span>
            </div>
            <div className="mt-1 h-1.5 rounded-full bg-muted">
              <div className="h-1.5 rounded-full" style={{ width: `${total > 0 ? (r.value / total) * 100 : 0}%`, background: r.color ?? "hsl(var(--primary))" }} />
            </div>
            <div className="mt-0.5 text-xs text-muted-foreground">{r.note}</div>
          </li>
        ))}
      </ul>
    </div>
  );
}

const MIX = [
  { key: "fresh", label: "Input sent fresh", color: "hsl(var(--chart-1))" },
  { key: "cacheRead", label: "Input read from cache", color: "hsl(var(--chart-2))" },
  { key: "cacheWrite", label: "Input written to cache", color: "hsl(var(--chart-3))" },
  { key: "output", label: "Output", color: "hsl(var(--chart-4))" },
] as const;

function CostPanel({ trace, prices }: { trace: Trace; prices: PriceBook }) {
  const agents = costByAgent(trace);
  const byModel = costByModel(trace);
  const toks = tokenMix(trace);
  const money = moneyMix(trace, prices);
  const totalTok = toks.fresh + toks.cacheRead + toks.cacheWrite + toks.output;
  const totalMoney = money.fresh + money.cacheRead + money.cacheWrite + money.output;
  const useMoney = money.priced && totalMoney > 0;
  return (
    <div className="grid gap-6 lg:grid-cols-3">
      <Bars title="By agent" total={trace.cost} rows={agents.map((a) => ({ key: a.key, label: a.label, value: a.cost, note: `${a.calls} model calls · ${tok(a.tokens)} tokens`, color: trace.colors?.get(a.label) ?? agentColor(a.label) }))} />
      <Bars title="By model" total={trace.cost} rows={byModel.map((m) => ({ key: m.key, label: m.label, value: m.cost, note: `${m.calls} calls · ${tok(m.tokens)} tokens` }))} />
      <div>
        <div className="mb-2 text-sm font-medium">{useMoney ? "What the money paid for" : "What the tokens were"}</div>
        <div className="flex h-3 overflow-hidden rounded-full bg-muted" role="img" aria-label="Split of the cost">
          {MIX.map((m) => {
            const v = useMoney ? money[m.key] : toks[m.key];
            const t = useMoney ? totalMoney : totalTok;
            return t > 0 && v > 0 ? <i key={m.key} className="block h-full" style={{ width: `${(v / t) * 100}%`, background: m.color }} /> : null;
          })}
        </div>
        <ul className="mt-3 space-y-1.5">
          {MIX.map((m) => (
            <li key={m.key} className="flex items-center justify-between gap-2 text-sm">
              <span className="flex items-center gap-2"><i className="inline-block h-2 w-2 rounded-full" style={{ background: m.color }} />{m.label}</span>
              <span className="text-xs tabular-nums text-muted-foreground">
                {tok(toks[m.key])}{useMoney && <span className="ml-2 text-foreground">{usd(money[m.key])}</span>}
              </span>
            </li>
          ))}
        </ul>
        {!useMoney && <p className="mt-2 text-xs text-muted-foreground">Prices for these models are not in the catalog, so the split is in tokens.</p>}
      </div>
    </div>
  );
}

function ContextPanel({ trace, windows, onFocus }: { trace: Trace; windows: Windows; onFocus: (id: string) => void }) {
  const pts = contextSeries(trace);
  if (!pts.length) return <p className="py-8 text-center text-sm text-muted-foreground">No model call in this trace.</p>;
  const evs = runtimeEvents(trace);
  const measured = evs.filter((e) => e.name === "context measured").map((e) => ({ at: e.at, tokens: eventValue(e.attributes, "context.tokens") ?? 0 }));
  const limit = evs.map((e) => eventValue(e.attributes, "context.limit") ?? 0).find((v) => v > 0);
  const compactions = evs.filter((e) => e.name === "context compacted");
  const w = windows(pts[0].model) ?? limit;
  const agents = [...new Set(pts.map((p) => p.agent))];
  const peak = Math.max(...pts.map((p) => p.tokens), ...measured.map((m) => m.tokens));
  return (
    <div>
      <div className="mb-2 flex flex-wrap items-baseline justify-between gap-2">
        <div className="text-sm font-medium">Context sent on each model call</div>
        <div className="flex flex-wrap gap-3 text-xs text-muted-foreground">
          {agents.map((a) => <span key={a} className="flex items-center gap-1.5"><i className="inline-block h-2 w-2 rounded-full" style={{ background: (trace.colors?.get(a) ?? agentColor(a)) }} />{a}</span>)}
          {measured.length > 0 && <span className="flex items-center gap-1.5"><i className="inline-block w-3 border-t-2 border-foreground/70" />counted by the runtime</span>}
          {compactions.length > 0 && <span className="flex items-center gap-1.5"><i className="inline-block h-3 border-l-2 border-chart-3" />compaction</span>}
          {w ? <span className="flex items-center gap-1.5"><i className="inline-block w-3 border-t border-dashed border-destructive" />window {tok(w)}</span> : null}
        </div>
      </div>
      <div className="h-64">
        <ResponsiveContainer width="100%" height="100%">
          <ScatterChart margin={{ top: 8, right: 16, bottom: 0, left: 0 }}>
            <CartesianGrid strokeDasharray="3 3" stroke="hsl(var(--border))" />
            <XAxis type="number" dataKey="at" domain={[0, trace.duration]} tickFormatter={(v: number) => dur(v)} tick={{ fontSize: 11, fill: "hsl(var(--muted-foreground))" }} />
            <YAxis type="number" dataKey="tokens" domain={[0, w && w < peak * 4 ? w : "auto"]} tickFormatter={(v: number) => tok(v)} width={48} tick={{ fontSize: 11, fill: "hsl(var(--muted-foreground))" }} />
            <ZAxis range={[46, 46]} />
            <Tooltip
              cursor={{ strokeDasharray: "3 3" }}
              contentStyle={{ background: "hsl(var(--popover))", border: "1px solid hsl(var(--border))", fontSize: 12 }}
              formatter={(v: number, name: string) => (name === "tokens" ? [tok(v), "context"] : [dur(v), "at"])}
            />
            {w && <ReferenceLine y={w} stroke="hsl(var(--destructive))" strokeDasharray="4 4" />}
            {compactions.map((c, i) => (
              <ReferenceLine key={`c${i}`} x={c.at} stroke={(eventValue(c.attributes, "compact.tokens_freed") ?? 1) === 0 ? "hsl(var(--destructive))" : "hsl(var(--chart-3))"} strokeWidth={2} />
            ))}
            {measured.length > 0 && <Scatter name="runtime" data={measured} fill="hsl(var(--foreground))" line={{ stroke: "hsl(var(--foreground))", strokeOpacity: 0.7, strokeWidth: 1.5 }} shape={() => null} legendType="none" isAnimationActive={false} />}
            {agents.map((a) => (
              <Scatter key={a} name={a} data={pts.filter((p) => p.agent === a)} fill={(trace.colors?.get(a) ?? agentColor(a))} onClick={(d: { stepId?: string }) => d.stepId && onFocus(d.stepId)} className="cursor-pointer" />
            ))}
          </ScatterChart>
        </ResponsiveContainer>
      </div>
      <p className="mt-1 text-xs text-muted-foreground">Each dot is one model call; a click opens it in the waterfall.</p>
    </div>
  );
}

function ErrorsPanel({ trace, onFocus }: { trace: Trace; onFocus: (id: string) => void }) {
  const groups = errorGroups(trace);
  if (!groups.length) return <p className="py-8 text-center text-sm text-muted-foreground">No step failed.</p>;
  return (
    <ul className="space-y-3">
      {groups.map((g) => (
        <li key={g.key} className="rounded-xl border border-destructive/30 bg-destructive/[0.04] p-3">
          <div className="flex flex-wrap items-center gap-2">
            <span className="rounded-full bg-destructive/15 px-2 text-xs font-medium tabular-nums text-destructive">{g.steps.length}×</span>
            <span className="font-medium">{g.tool}</span>
            {g.code && <span className="rounded-md border border-border px-1.5 font-mono text-xs text-muted-foreground">{g.code}</span>}
          </div>
          <p className="mt-1.5 whitespace-pre-wrap text-sm">{g.message}</p>
          <div className="mt-2 flex flex-wrap gap-1.5">
            {g.steps.map((s) => (
              <button key={s.id} type="button" onClick={() => onFocus(s.id)} className="rounded-md border border-border bg-background/60 px-2 py-0.5 text-xs text-muted-foreground hover:text-foreground">
                {agentOf(s, trace.steps)} · +{dur(s.start)}
              </button>
            ))}
          </div>
        </li>
      ))}
    </ul>
  );
}

export function TraceTabs({ trace, prices, windows, onFocus, tab, onTab, steps, selected }: { trace: Trace; prices: PriceBook; windows: Windows; onFocus: (id: string) => void; tab: string; onTab: (t: string) => void; steps: React.ReactNode; selected?: string | null }) {
  const errs = errorGroups(trace).reduce((a, g) => a + g.steps.length, 0);
  const said = useTraceFeedback(trace.id).data?.items ?? [];
  const bad = said.filter((f) => (f.score ?? 0) < 0).length;
  return (
    <TabbedCard
      label="Trace views"
      value={tab}
      onValueChange={onTab}
      tabs={[
        { value: "steps", label: "Steps", badge: <TabCount value={trace.steps.size} />, content: steps, flush: true, keepMounted: true },
        { value: "cost", label: "Cost", badge: <TabCount value={usd(trace.cost)} />, content: <CostPanel trace={trace} prices={prices} /> },
        { value: "context", label: "Context", content: <ContextPanel trace={trace} windows={windows} onFocus={onFocus} /> },
        { value: "errors", label: "Errors", badge: <TabCount value={errs} tone={errs ? "destructive" : "muted"} />, content: <ErrorsPanel trace={trace} onFocus={onFocus} /> },
        { value: "feedback", label: "Feedback", badge: <TabCount value={said.length} tone={bad ? "destructive" : "muted"} />, content: <TraceFeedback trace={trace} selected={selected} onFocus={onFocus} /> },
      ]}
    />
  );
}
