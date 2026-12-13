import { useMemo, useState } from "react";
import { Link, useParams, useSearchParams } from "react-router-dom";
import { ArrowLeft } from "lucide-react";
import { CartesianGrid, Legend, Line, LineChart, ResponsiveContainer, Tooltip, XAxis, YAxis } from "recharts";
import { PageContainer, SectionHeader } from "@/components/admin/Primitives";
import { PeriodPicker } from "@/components/admin/PeriodPicker";
import { Paged } from "@/components/admin/Paged";
import { TableEmpty, TableError, TableLoading } from "@/components/admin/TableStates";
import { Button } from "@/components/ui/button";
import { useExperiment, useExperiments, useVersionTrend, type VariantStats } from "@/lib/api/experiments";
import { agentColor, dur, tok, usd } from "@/lib/traces/format";
import { cn } from "@/lib/utils";

const pct = (v: number) => `${Math.round(v * 100)}%`;

function change(base: number, v: number, lowerIsBetter = true): { text: string; good: boolean | null } {
  if (!base) return { text: "—", good: null };
  const d = (v - base) / base;
  if (Math.abs(d) < 0.005) return { text: "same", good: null };
  return { text: `${d > 0 ? "+" : "−"}${Math.round(Math.abs(d) * 100)}%`, good: lowerIsBetter ? d < 0 : d > 0 };
}

function Delta({ base, value, lowerIsBetter = true }: { base: number; value: number; lowerIsBetter?: boolean }) {
  const c = change(base, value, lowerIsBetter);
  return <span className={cn("ml-1.5 text-xs", c.good === true && "text-emerald-400", c.good === false && "text-destructive", c.good === null && "text-muted-foreground")}>{c.text}</span>;
}

const ROWS: { label: string; value: (v: VariantStats) => number; show: (v: VariantStats) => string; lowerIsBetter?: boolean }[] = [
  { label: "Cost per message", value: (v) => v.cost_per_message_usd, show: (v) => usd(v.cost_per_message_usd) },
  { label: "Total cost", value: (v) => v.cost_usd, show: (v) => usd(v.cost_usd) },
  { label: "Read from cache", value: (v) => v.cache_read_share, show: (v) => pct(v.cache_read_share), lowerIsBetter: false },
  { label: "Written to cache", value: (v) => v.cache_write_tokens, show: (v) => tok(v.cache_write_tokens) },
  { label: "Peak context", value: (v) => v.peak_prompt_tokens, show: (v) => tok(v.peak_prompt_tokens) },
  { label: "Latency p50", value: (v) => v.latency_p50_ms, show: (v) => dur(v.latency_p50_ms) },
  { label: "Latency p95", value: (v) => v.latency_p95_ms, show: (v) => dur(v.latency_p95_ms) },
  { label: "Errors", value: (v) => v.errors, show: (v) => String(v.errors) },
  { label: "Model calls", value: (v) => v.calls, show: (v) => v.calls.toLocaleString() },
];

/** One experiment: its variants side by side against the first one, then conversation by conversation. */
export function ExperimentDetail() {
  const { name = "" } = useParams<{ name: string }>();
  const q = useExperiment(name);
  const variants = q.data?.variants ?? [];
  const [baseName, setBase] = useState("");
  const base = variants.find((v) => v.variant === baseName) ?? variants[0];
  const sessions = useMemo(() => {
    const m = new Map<string, Record<string, { cost: number; calls: number; peak: number }>>();
    for (const s of q.data?.sessions ?? []) {
      const prefix = `replay-${s.variant}-`;
      const key = s.source_session_id || (s.session_id.startsWith(prefix) ? s.session_id.slice(prefix.length) : s.session_id);
      const row = m.get(key) ?? {};
      row[s.variant] = { cost: s.cost_usd, calls: s.calls, peak: s.peak_prompt_tokens };
      m.set(key, row);
    }
    return [...m.entries()];
  }, [q.data]);
  return (
    <PageContainer>
      <div className="mb-3">
        <Button variant="ghost" size="sm" asChild>
          <Link to="/experiments"><ArrowLeft className="mr-1 h-4 w-4" /> Experiments</Link>
        </Button>
      </div>
      <SectionHeader title={name} description="Each variant against the baseline: the same conversations replayed on another runtime, model or setting." />
      {q.isLoading ? <TableLoading rows={8} /> : q.error ? <TableError title="Could not load the experiment" onRetry={() => q.refetch()} /> : (
        <>
          <div className="mb-3 flex flex-wrap items-center gap-2 text-sm">
            <span className="text-muted-foreground">Baseline</span>
            {variants.map((v) => (
              <button key={v.variant} type="button" aria-pressed={v.variant === base?.variant} onClick={() => setBase(v.variant)} className={cn("rounded-md border px-2.5 py-1 font-mono text-xs", v.variant === base?.variant ? "border-primary bg-primary/10 text-primary" : "border-border text-muted-foreground hover:text-foreground")}>
                {v.variant || "(no variant)"}
              </button>
            ))}
          </div>
          <div className="overflow-hidden rounded-xl border border-border bg-card">
            <table className="w-full text-sm">
              <thead className="text-left text-xs text-muted-foreground">
                <tr className="border-b border-border">
                  <th className="px-3 py-2.5 font-normal" />
                  {variants.map((v) => (
                    <th key={v.variant} className="px-3 py-2.5 text-right font-normal">
                      <span className="inline-flex items-center gap-1.5 text-sm font-medium text-foreground"><i className="h-2 w-2 rounded-full" style={{ background: agentColor(v.variant) }} />{v.variant || "(no variant)"}</span>
                      <span className="block font-mono text-[11px]">{(v.versions ?? []).join(", ") || "—"} · {v.messages} messages</span>
                    </th>
                  ))}
                </tr>
              </thead>
              <tbody>
                {ROWS.map((r) => (
                  <tr key={r.label} className="border-b border-border/60">
                    <td className="px-3 py-2.5 text-muted-foreground">{r.label}</td>
                    {variants.map((v) => (
                      <td key={v.variant} className="px-3 py-2.5 text-right tabular-nums">
                        {r.show(v)}
                        {base && v.variant !== base.variant && <Delta base={r.value(base)} value={r.value(v)} lowerIsBetter={r.lowerIsBetter ?? true} />}
                      </td>
                    ))}
                  </tr>
                ))}
              </tbody>
            </table>
          </div>
          <section className="mt-4 overflow-hidden rounded-xl border border-border bg-card">
            <header className="border-b border-border px-4 py-3">
              <h3 className="text-sm font-semibold">Conversation by conversation</h3>
              <p className="text-xs text-muted-foreground">Cost and peak context of each replayed conversation, per variant</p>
            </header>
            <Paged rows={sessions}>{(page) => (
            <table className="w-full text-sm">
              <thead className="text-left text-xs text-muted-foreground">
                <tr className="border-b border-border">
                  <th className="px-3 py-2 font-normal">Conversation</th>
                  {variants.map((v) => <th key={v.variant} className="px-3 py-2 text-right font-normal">{v.variant || "(no variant)"}</th>)}
                </tr>
              </thead>
              <tbody>
                {page.map(([key, row]) => (
                  <tr key={key} className="border-b border-border/60">
                    <td className="px-3 py-2 font-mono text-xs">{key}</td>
                    {variants.map((v) => {
                      const c = row[v.variant];
                      const b = base ? row[base.variant] : undefined;
                      return (
                        <td key={v.variant} className="px-3 py-2 text-right tabular-nums">
                          {c ? <>{usd(c.cost)}<span className="ml-1.5 text-xs text-muted-foreground">{tok(c.peak)}</span>{b && v.variant !== base?.variant && <Delta base={b.cost} value={c.cost} />}</> : <span className="text-muted-foreground">—</span>}
                        </td>
                      );
                    })}
                  </tr>
                ))}
              </tbody>
            </table>
            )}</Paged>
          </section>
        </>
      )}
    </PageContainer>
  );
}

function VersionTrend({ days }: { days: number }) {
  const q = useVersionTrend(days);
  const { rows, versions } = useMemo(() => {
    const byDay = new Map<string, Record<string, number | string>>();
    const vs = new Set<string>();
    for (const p of q.data?.points ?? []) {
      if (!p.messages) continue;
      const v = p.version || "unknown";
      vs.add(v);
      const row = byDay.get(p.day) ?? { day: p.day };
      row[v] = p.cost_per_message_usd;
      byDay.set(p.day, row);
    }
    return { rows: [...byDay.values()], versions: [...vs] };
  }, [q.data]);
  if (q.isLoading) return <TableLoading rows={4} />;
  if (!rows.length) return <TableEmpty title="No message with a version yet" description="Runtimes send their version with each model call; it appears here day by day." />;
  return (
    <div className="h-72 rounded-xl border border-border bg-card p-3">
      <ResponsiveContainer width="100%" height="100%">
        <LineChart data={rows}>
          <CartesianGrid strokeDasharray="3 3" stroke="hsl(var(--border))" />
          <XAxis dataKey="day" tick={{ fontSize: 10, fill: "hsl(var(--muted-foreground))" }} />
          <YAxis tickFormatter={(v: number) => usd(v)} width={64} tick={{ fontSize: 10, fill: "hsl(var(--muted-foreground))" }} />
          <Tooltip contentStyle={{ background: "hsl(var(--popover))", border: "1px solid hsl(var(--border))", fontSize: 12 }} formatter={(v: number, name: string) => [usd(v), `cost per message · ${name}`]} />
          <Legend wrapperStyle={{ fontSize: 12 }} />
          {versions.map((v) => <Line key={v} type="monotone" dataKey={v} stroke={agentColor(v)} strokeWidth={2} dot={{ r: 2 }} connectNulls />)}
        </LineChart>
      </ResponsiveContainer>
    </div>
  );
}

/** Experiments compare variants of the same conversations; versions show how each release changed the cost of a message. */
export default function Experiments() {
  const [params, setParams] = useSearchParams();
  const days = Number(params.get("days") ?? 30);
  const q = useExperiments(days);
  return (
    <PageContainer>
      <SectionHeader title="Experiments" description="Replays compared variant by variant, and every release's cost per message." action={<PeriodPicker days={days} onChange={(d) => setParams({ days: String(d) }, { replace: true })} from={7} />} />
      <h3 className="mb-2 text-sm font-semibold">Cost per message, by version</h3>
      <VersionTrend days={days} />
      <h3 className="mb-2 mt-6 text-sm font-semibold">Experiments</h3>
      {q.isLoading ? <TableLoading rows={4} /> : q.error ? <TableError title="Could not load the experiments" onRetry={() => q.refetch()} /> : !(q.data?.experiments ?? []).length ? (
        <TableEmpty title="No experiment yet" description="Replay conversations with runtimed replay, or run a runtime with TIDE_LLM_EXPERIMENT and TIDE_LLM_EXPERIMENT_VARIANT set." />
      ) : (
        <div className="overflow-hidden rounded-xl border border-border bg-card">
          <Paged rows={q.data?.experiments ?? []}>{(page) => (
          <table className="w-full text-sm">
            <thead className="text-left text-xs text-muted-foreground">
              <tr className="border-b border-border">
                <th className="px-3 py-2 font-normal">Experiment</th>
                <th className="px-3 py-2 text-right font-normal">Variants</th>
                <th className="px-3 py-2 text-right font-normal">Conversations</th>
                <th className="px-3 py-2 text-right font-normal">Model calls</th>
                <th className="px-3 py-2 text-right font-normal">Cost</th>
                <th className="px-3 py-2 text-right font-normal">Last run</th>
              </tr>
            </thead>
            <tbody>
              {page.map((e) => (
                <tr key={e.experiment} className="border-b border-border/60 hover:bg-muted/40">
                  <td className="px-3 py-2.5"><Link to={`/experiments/${encodeURIComponent(e.experiment)}`} className="font-medium text-primary hover:underline">{e.experiment}</Link></td>
                  <td className="px-3 py-2.5 text-right tabular-nums">{e.variants}</td>
                  <td className="px-3 py-2.5 text-right tabular-nums">{e.sessions}</td>
                  <td className="px-3 py-2.5 text-right tabular-nums">{e.calls.toLocaleString()}</td>
                  <td className="px-3 py-2.5 text-right tabular-nums">{usd(e.cost_usd)}</td>
                  <td className="whitespace-nowrap px-3 py-2.5 text-right text-muted-foreground">{new Date(e.last_at).toLocaleString()}</td>
                </tr>
              ))}
            </tbody>
          </table>
          )}</Paged>
        </div>
      )}
    </PageContainer>
  );
}
