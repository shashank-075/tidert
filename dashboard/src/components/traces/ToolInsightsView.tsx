import { useMemo, useState, type ReactNode } from "react";
import { Link, useSearchParams } from "react-router-dom";
import { AlertTriangle, ArrowRight, Info, Search, Sparkles } from "lucide-react";
import { TableEmpty, TableError, TableLoading } from "@/components/admin/TableStates";
import { Paged } from "@/components/admin/Paged";
import { SortHeader } from "@/components/admin/SortHeader";
import { TableScroll } from "@/components/ui/table-scroll";
import { Sheet, SheetContent, SheetHeader, SheetTitle } from "@/components/ui/sheet";
import { useSort, useSorted } from "@/lib/sort";
import { tracesDisabled, useToolInsights, type ToolFinding, type ToolInsights, type ToolUsage } from "@/lib/api/traces";
import { dur, tok } from "@/lib/traces/format";
import { ago, when } from "@/lib/traces/when";
import { cn } from "@/lib/utils";
import { MiniBars, TrendChart } from "./charts";
import { periodParams, previousKept, type Period } from "@/lib/period";
import { DeltaLine } from "@/components/admin/PeriodControl";
import { delta } from "@/lib/delta";

const pct = (r: number) => `${Math.round(r * 100)}%`;
const SIZE_LABELS = ["≤500", "≤2k", "≤8k", "≤32k", ">32k"];

function rateTone(r: number) {
  return r >= 0.2 ? "text-destructive" : r > 0 ? "text-amber-400" : "text-muted-foreground";
}

function Kpi({ label, value, hint, tone, delta }: { label: string; value: string; hint?: string; tone?: string; delta?: ReactNode }) {
  return (
    <div className="min-w-0 rounded-xl border border-border bg-card px-3 py-2">
      <div className="font-mono text-[10px] uppercase tracking-wider text-muted-foreground">{label}</div>
      <div className={cn("text-lg font-semibold tabular-nums", tone)}>{value}</div>
      {delta}
      {hint && <div className="mt-0.5 truncate text-xs text-muted-foreground">{hint}</div>}
    </div>
  );
}

function Rate({ errors, calls }: { errors: number; calls: number }) {
  const r = calls ? errors / calls : 0;
  return (
    <div className="flex items-center gap-2">
      <div className="h-1.5 w-14 overflow-hidden rounded-full bg-muted">
        <div className={cn("h-full rounded-full", r >= 0.2 ? "bg-destructive" : r > 0 ? "bg-amber-400" : "bg-emerald-500")} style={{ width: `${Math.max(r * 100, r > 0 ? 6 : 0)}%` }} />
      </div>
      <span className={cn("w-9 text-right tabular-nums", rateTone(r))}>{pct(r)}</span>
    </div>
  );
}

const SEVERITY = {
  high: { icon: AlertTriangle, tone: "text-destructive", ring: "border-destructive/40 bg-destructive/[0.06]" },
  medium: { icon: AlertTriangle, tone: "text-amber-400", ring: "border-amber-500/30 bg-amber-500/[0.05]" },
  info: { icon: Info, tone: "text-sky-400", ring: "border-border bg-card" },
} as const;

function Findings({ findings, onTool }: { findings: ToolFinding[]; onTool: (name: string) => void }) {
  const [all, setAll] = useState(false);
  if (!findings.length) {
    return (
      <div className="flex h-full items-center gap-2 px-4 py-3 text-sm text-muted-foreground">
        <Sparkles className="size-4 text-emerald-500" /> Nothing stands out: no tool fails often, loops, floods the context or is invented.
      </div>
    );
  }
  const shown = all ? findings : findings.slice(0, 4);
  return (
    <div>
      <ul className={cn("divide-y divide-border/60", all && "max-h-[260px] overflow-y-auto")}>
        {shown.map((f, i) => {
          const s = SEVERITY[f.severity] ?? SEVERITY.info;
          return (
            <li key={i} className="flex items-start gap-2.5 px-3 py-2">
              <s.icon className={cn("mt-0.5 size-3.5 shrink-0", s.tone)} />
              <div className="min-w-0 flex-1">
                <div className="truncate text-[13px] font-medium" title={f.title}>{f.title}</div>
                <div className="truncate text-xs text-muted-foreground" title={f.detail}>{f.detail}</div>
              </div>
              <div className="flex shrink-0 gap-3 pt-0.5 text-xs">
                {f.tool && <button type="button" onClick={() => onTool(f.tool!)} className="text-primary hover:underline">See the tool</button>}
                {f.trace_id && <Link to={`/traces/${f.trace_id}`} className="text-primary hover:underline">Open a trace</Link>}
              </div>
            </li>
          );
        })}
      </ul>
      {findings.length > 4 && (
        <button type="button" onClick={() => setAll((v) => !v)} className="w-full border-t border-border/60 px-3 py-1.5 text-left text-xs text-muted-foreground hover:text-foreground">
          {all ? "Show fewer" : `Show ${findings.length - 4} more`}
        </button>
      )}
    </div>
  );
}

type Key = "name" | "calls" | "turns" | "failed" | "retried" | "tokens" | "p95" | "last";

function value(u: ToolUsage, k: Key): number | string {
  switch (k) {
    case "name": return u.name;
    case "calls": return u.calls;
    case "turns": return u.turn_share;
    case "failed": return u.error_rate;
    case "retried": return u.retried_after_failure;
    case "tokens": return u.next_input.avg;
    case "p95": return u.latency.p95;
    default: return u.last_ns;
  }
}

function ToolTable({ tools, onTool }: { tools: ToolUsage[]; onTool: (name: string) => void }) {
  const [sort, onSort] = useSort<Key>({ key: "calls", dir: "desc" });
  const rows = useSorted(tools, sort, value);
  if (!rows.length) return <TableEmpty title="No tool call in this window" description="Calls appear here once agent turns are traced." />;
  return (
    <Paged rows={rows} size={10}>{(page) => (
      <TableScroll surface={false}>
        <table className="w-full text-sm">
          <thead className="text-left text-xs text-muted-foreground">
            <tr className="border-b border-border">
              <SortHeader label="Tool" sortKey="name" sort={sort} onSort={onSort} />
              <SortHeader label="Calls" sortKey="calls" sort={sort} onSort={onSort} align="right" />
              <th className="px-3 py-2 font-normal">Trend</th>
              <SortHeader label="Turns" sortKey="turns" sort={sort} onSort={onSort} align="right" />
              <SortHeader label="Failed" sortKey="failed" sort={sort} onSort={onSort} />
              <SortHeader label="Retried" sortKey="retried" sort={sort} onSort={onSort} align="right" />
              <SortHeader label="Next input +" sortKey="tokens" sort={sort} onSort={onSort} align="right" />
              <SortHeader label="p95" sortKey="p95" sort={sort} onSort={onSort} align="right" />
              <SortHeader label="Last used" sortKey="last" sort={sort} onSort={onSort} align="right" />
            </tr>
          </thead>
          <tbody>
            {page.map((u) => (
              <tr key={u.name} onClick={() => onTool(u.name)} className="cursor-pointer border-b border-border/60 align-middle hover:bg-muted/40">
                <td className="max-w-[340px] px-3 py-1.5">
                  <div className="flex min-w-0 items-center gap-1.5 text-[11px] text-muted-foreground">
                    <span className="truncate font-mono text-xs text-foreground" title={u.name}>{u.name}</span>
                    {u.kind === "discovery" && <span className="shrink-0 rounded bg-sky-500/15 px-1 text-sky-400">discovery</span>}
                    {u.via_discovery > 0 && <span className="shrink-0" title="Reached through execute_tool after a search">{u.via_discovery} via search</span>}
                    {u.loop_turns > 0 && <span className="shrink-0 text-amber-400" title="Turns where it ran 5 or more times">loops ×{u.loop_turns}</span>}
                    {u.declined > 0 && <span className="shrink-0">{u.declined} declined</span>}
                    {u.interrupted > 0 && <span className="shrink-0" title="No result when the turn ended: a new message or a restart cut it">{u.interrupted} cut off</span>}
                  </div>
                </td>
                <td className="whitespace-nowrap px-3 py-1.5 text-right tabular-nums">{u.calls.toLocaleString()} <span className="text-[11px] text-muted-foreground">{pct(u.share)}</span></td>
                <td className="px-3 py-1.5"><MiniBars points={u.trend.slice(-24).map((p) => ({ total: p.calls, failed: p.errors }))} /></td>
                <td className="whitespace-nowrap px-3 py-1.5 text-right tabular-nums" title={`${u.per_turn_avg.toFixed(1)} calls a turn, at most ${u.per_turn_max}`}>{pct(u.turn_share)} <span className="text-[11px] text-muted-foreground">{u.per_turn_avg.toFixed(1)}/turn</span></td>
                <td className="px-3 py-1.5"><Rate errors={u.errors} calls={u.calls} /></td>
                <td className={cn("px-3 py-1.5 text-right tabular-nums", u.retried_after_failure ? "text-amber-400" : "text-muted-foreground")}>
                  {u.errors ? `${u.retried_after_failure}/${u.errors}` : "—"}
                </td>
                <td className="whitespace-nowrap px-3 py-1.5 text-right tabular-nums" title={u.next_input.measured ? `Average of ${u.next_input.measured} calls that ran alone; p95 ${tok(Math.round(u.next_input.p95))}. Tokens the provider counted.` : u.next_input.grouped ? "Only called together with other tools: counted as a group, see the trace" : "Not measured"}>
                  {u.next_input.measured ? <>{tok(Math.round(u.next_input.avg))} <span className="text-[11px] text-muted-foreground">p95 {tok(Math.round(u.next_input.p95))}</span></> : "—"}
                </td>
                <td className="px-3 py-1.5 text-right tabular-nums">{dur(u.latency.p95)}</td>
                <td className="whitespace-nowrap px-3 py-1.5 text-right text-xs text-muted-foreground" title={when(u.last_ns)}>{ago(u.last_ns)}</td>
              </tr>
            ))}
          </tbody>
        </table>
      </TableScroll>
    )}</Paged>
  );
}

function Discovery({ d, turns }: { d: ToolInsights["discovery"]; turns: number }) {
  return (
    <section className="grid gap-3 p-3 lg:grid-cols-3">
      <div className="rounded-xl border border-border bg-card p-4">
        <h3 className="flex items-center gap-2 text-sm font-medium"><Search className="size-4 text-muted-foreground" /> What agents search for</h3>
        <p className="mt-1 text-xs text-muted-foreground">{d.searches.toLocaleString()} searches in {d.search_turns} of {turns} turns · {d.searches_per_turn.toFixed(1)} a turn</p>
        <ul className="mt-3 space-y-1.5">
          {d.queries.slice(0, 10).map((q) => (
            <li key={q.query} className="flex items-baseline justify-between gap-3 text-[13px]">
              <Link to={`/traces/${q.trace_id}`} className="truncate hover:underline" title={q.query}>“{q.query}”</Link>
              <span className="shrink-0 font-mono text-xs text-muted-foreground">{q.count}×</span>
            </li>
          ))}
          {!d.queries.length && <li className="text-xs text-muted-foreground">Search queries appear here once the runtime records them.</li>}
        </ul>
      </div>
      <div className="rounded-xl border border-border bg-card p-4">
        <h3 className="text-sm font-medium">Reached through a search</h3>
        <p className="mt-1 text-xs text-muted-foreground">Tools the agent ran with execute_tool. Loading the frequent ones with its first tools saves a search each time.</p>
        <ul className="mt-3 space-y-1.5">
          {d.reached.map((n) => (
            <li key={n.name} className="flex items-baseline justify-between gap-3 text-[13px]">
              <span className="truncate font-mono text-xs">{n.name}</span>
              <span className="shrink-0 font-mono text-xs text-muted-foreground">{n.count}×</span>
            </li>
          ))}
          {!d.reached.length && <li className="text-xs text-muted-foreground">None in this window.</li>}
        </ul>
      </div>
      <div className="rounded-xl border border-border bg-card p-4">
        <h3 className="text-sm font-medium">Tools the agents do not have</h3>
        <p className="mt-1 text-xs text-muted-foreground">Names the model invented or borrowed from another agent; the runtime refused them.</p>
        <ul className="mt-3 space-y-1.5">
          {d.unknown_tools.map((n) => (
            <li key={n.name} className="flex items-baseline justify-between gap-3 text-[13px]">
              {n.trace_id ? <Link to={`/traces/${n.trace_id}`} className="truncate font-mono text-xs text-destructive hover:underline">{n.name}</Link> : <span className="truncate font-mono text-xs text-destructive">{n.name}</span>}
              <span className="shrink-0 font-mono text-xs text-muted-foreground">{n.count}×</span>
            </li>
          ))}
          {!d.unknown_tools.length && <li className="text-xs text-emerald-500">None: every call named a real tool.</li>}
        </ul>
      </div>
    </section>
  );
}

function Stat({ label, value, sub }: { label: string; value: string; sub?: string }) {
  return (
    <div>
      <div className="font-mono text-[10px] uppercase tracking-wider text-muted-foreground">{label}</div>
      <div className="mt-0.5 text-base font-semibold tabular-nums">{value}</div>
      {sub && <div className="text-[11px] text-muted-foreground">{sub}</div>}
    </div>
  );
}

function Flow({ title, items }: { title: string; items: { name: string; count: number }[] }) {
  const total = items.reduce((s, i) => s + i.count, 0) || 1;
  return (
    <div className="min-w-0 flex-1">
      <div className="font-mono text-[10px] uppercase tracking-wider text-muted-foreground">{title}</div>
      <ul className="mt-1.5 space-y-1">
        {items.map((i) => (
          <li key={i.name} className="relative overflow-hidden rounded-md border border-border/60 px-2 py-1 text-xs">
            <div className="absolute inset-y-0 left-0 bg-primary/10" style={{ width: `${(i.count / total) * 100}%` }} />
            <span className="relative flex justify-between gap-2"><span className="truncate font-mono">{i.name}</span><span className="text-muted-foreground">{i.count}</span></span>
          </li>
        ))}
        {!items.length && <li className="text-xs text-muted-foreground">Nothing: first or last of its turns.</li>}
      </ul>
    </div>
  );
}

function ToolDetail({ tool, bucket, period }: { tool: ToolUsage; bucket: "hour" | "day"; period: Period }) {
  const peak = Math.max(1, ...tool.next_input.sizes);
  const link = (failed = false) => `/traces?${periodParams(period)}&tool=${encodeURIComponent(tool.name)}${failed ? "&tool_failed=true" : ""}`;
  return (
    <div className="space-y-6 pb-8">
      <div className="grid grid-cols-2 gap-4 sm:grid-cols-4">
        <Stat label="Calls" value={tool.calls.toLocaleString()} sub={`${tool.direct} direct · ${tool.via_discovery} via search`} />
        <Stat label="Turns" value={`${tool.turns}`} sub={`${pct(tool.turn_share)} of turns · ${tool.sessions} sessions · ${tool.users} users`} />
        <Stat label="Failed" value={pct(tool.error_rate)} sub={`${tool.errors} of ${tool.calls}`} />
        <Stat label="Per turn" value={tool.per_turn_avg.toFixed(1)} sub={`max ${tool.per_turn_max}${tool.loop_turns ? ` · loops in ${tool.loop_turns}` : ""}`} />
      </div>

      <section>
        <h3 className="mb-2 text-sm font-medium">Calls over time</h3>
        <div className="rounded-xl border border-border bg-card p-3"><TrendChart points={tool.trend} bucket={bucket} className="h-[140px]" /></div>
      </section>

      <section>
        <h3 className="mb-2 text-sm font-medium">How it fails</h3>
        {tool.error_groups.length ? (
          <ul className="space-y-1.5">
            {tool.error_groups.map((g) => (
              <li key={g.message} className="rounded-lg border border-border bg-card px-3 py-2">
                <Link to={`/traces/${g.trace_id}`} className="group flex items-baseline gap-2">
                  <span className="rounded-full bg-destructive/15 px-1.5 font-mono text-[11px] text-destructive">{g.count}×</span>
                  <span className="text-[13px] group-hover:underline">{g.message}</span>
                </Link>
                {!!g.last_ns && <div className="mt-0.5 pl-9 text-[11px] text-muted-foreground">last {when(g.last_ns)} · {ago(g.last_ns)}</div>}
              </li>
            ))}
          </ul>
        ) : (
          <p className="text-sm text-muted-foreground">No failure in this window.</p>
        )}
        {(tool.errors > 0 || tool.declined > 0 || tool.interrupted > 0) && (
          <div className="mt-3 grid grid-cols-2 gap-4 sm:grid-cols-4">
            <Stat label="Called again after failing" value={`${tool.retried_after_failure}/${tool.errors}`} sub="same tool, later in the turn" />
            <Stat label="Turn still done" value={`${tool.recovered_after_failure}/${tool.errors}`} sub="the agent got past it" />
            <Stat label="Declined" value={String(tool.declined)} sub="by a person, not failures" />
            <Stat label="Cut off" value={String(tool.interrupted)} sub="no result when the turn ended" />
          </div>
        )}
      </section>

      <section>
        <h3 className="mb-2 text-sm font-medium">What it adds to the next model call</h3>
        <p className="mb-2 text-xs text-muted-foreground">Input tokens the provider counted: the next model call's input minus the one before. That holds the agent's message asking for the tool and the tool's result.</p>
        {tool.next_input.measured > 0 ? (
          <>
            <div className="grid grid-cols-2 gap-4 sm:grid-cols-4">
              <Stat label="Average" value={`+${tok(Math.round(tool.next_input.avg))} tokens`} sub={`${tool.next_input.measured} of ${tool.calls} calls measured`} />
              <Stat label="p95" value={`+${tok(Math.round(tool.next_input.p95))}`} />
              <Stat label="Largest" value={`+${tok(Math.round(tool.next_input.max))}`} />
              <Stat label="Of all tool rounds" value={pct(tool.next_input.share)} sub={`${tok(tool.next_input.total)} tokens`} />
            </div>
            <div className="mt-3">
              <div className="flex h-20 items-end gap-3 border-b border-border">
                {tool.next_input.sizes.map((n, i) => (
                  <div key={i} className="flex h-full flex-1 flex-col items-center justify-end gap-1">
                    {n > 0 && <span className="text-[10px] tabular-nums text-muted-foreground">{n}</span>}
                    {n > 0 && <div className={cn("w-full max-w-[56px] rounded-t-[3px]", i >= 3 ? "bg-amber-400/80" : "bg-primary/80")} style={{ height: `${Math.max((n / peak) * 78, 6)}%` }} />}
                  </div>
                ))}
              </div>
              <div className="mt-1 flex gap-3">
                {SIZE_LABELS.map((l) => <span key={l} className="flex-1 text-center font-mono text-[10px] text-muted-foreground">{l}</span>)}
              </div>
            </div>
            {tool.next_input.max_trace && <Link to={`/traces/${tool.next_input.max_trace}`} className="mt-2 inline-block text-xs text-primary hover:underline">Open the largest</Link>}
          </>
        ) : (
          <p className="text-sm text-muted-foreground">{tool.next_input.grouped ? `Its ${tool.next_input.grouped} measured calls ran together with other tools: they are counted only as a group, in each trace.` : "Not measured: no model call before and after its calls, or the context was compacted in between."}</p>
        )}
        {tool.next_input.measured > 0 && tool.next_input.grouped > 0 && <p className="mt-2 text-xs text-muted-foreground">{tool.next_input.grouped} other calls ran together with other tools and are counted only as a group.</p>}
      </section>

      <section>
        <h3 className="mb-2 text-sm font-medium">How long it runs</h3>
        <div className="grid grid-cols-2 gap-4 sm:grid-cols-4">
          <Stat label="p50" value={dur(tool.latency.p50)} />
          <Stat label="p95" value={dur(tool.latency.p95)} />
          <Stat label="Slowest" value={dur(tool.latency.max)} />
          <Stat label="Of time in tools" value={pct(tool.latency.share)} sub={dur(tool.latency.total)} />
        </div>
        {tool.latency.approval_wait > 0 && <p className="mt-2 text-xs text-muted-foreground">Besides, its calls waited {dur(tool.latency.approval_wait)} for a person to approve them: not counted above.</p>}
        {tool.latency.slowest_trace && <Link to={`/traces/${tool.latency.slowest_trace}`} className="mt-2 inline-block text-xs text-primary hover:underline">Open the slowest call</Link>}
      </section>

      <section>
        <h3 className="mb-2 text-sm font-medium">Where it sits in a turn</h3>
        <div className="flex items-start gap-3">
          <Flow title="Called right before" items={tool.before} />
          <ArrowRight className="mt-6 size-4 shrink-0 text-muted-foreground" />
          <div className="mt-5 shrink-0 rounded-md border border-primary/40 bg-primary/10 px-2 py-1 font-mono text-xs">{tool.name.split(/[.]/).pop()}</div>
          <ArrowRight className="mt-6 size-4 shrink-0 text-muted-foreground" />
          <Flow title="Called right after" items={tool.after} />
        </div>
      </section>

      <section className="flex flex-wrap gap-4 border-t border-border pt-4 text-sm">
        <Link to={link()} className="text-primary hover:underline">All its traces</Link>
        {tool.errors > 0 && <Link to={link(true)} className="text-destructive hover:underline">Traces where it failed</Link>}
        {tool.per_turn_max_trace && tool.per_turn_max > 1 && <Link to={`/traces/${tool.per_turn_max_trace}`} className="text-primary hover:underline">The turn that called it most ({tool.per_turn_max}×)</Link>}
        <span className="text-xs text-muted-foreground">First used {ago(tool.first_ns)} · last {ago(tool.last_ns)}</span>
      </section>
    </div>
  );
}

/** How the agents use their tools: what they call, what fails and how they react, what floods the context, what is slow, what they search for, and what to look at first. */
export function ToolInsightsView({ period, appId }: { period: Period; appId?: string }) {
  const q = useToolInsights(period.span, appId);
  const prev = useToolInsights(period.previous.span, appId, period.compare);
  const [params, setParams] = useSearchParams();
  const selected = params.get("tool_name") ?? "";
  const openTool = (name: string) => {
    const next = new URLSearchParams(params);
    if (name) next.set("tool_name", name);
    else next.delete("tool_name");
    setParams(next, { replace: true });
  };
  const data = q.data;
  const [tab, setTab] = useState<"tools" | "discovery">("tools");
  const tool = useMemo(() => data?.tools.find((t) => t.name === selected), [data, selected]);
  if (q.isLoading) return <TableLoading rows={8} />;
  if (tracesDisabled(q.error)) return <TableEmpty title="Traces are not stored on this gateway" description="Tool statistics come from the stored traces (TIDE_GATEWAY_TRACES)." />;
  if (q.error || !data) return <TableError title="Could not load the tool statistics" onRetry={() => q.refetch()} />;
  const failRate = data.calls ? data.errors / data.calls : 0;
  const turns = Math.max(data.turns, data.turns_with_tools);
  const p = period.compare && previousKept(period, data.kept_from_ns) ? prev.data : undefined;
  const pTurns = p ? Math.max(p.turns, p.turns_with_tools) : 0;
  const calls = Math.min(data.calls, p?.calls ?? 0);
  const line = (now: number, before: number | undefined, o: Parameters<typeof delta>[2]) => <DeltaLine compact period={period} {...delta(now, before, o)} />;
  return (
    <div className="space-y-3">
      <div className="grid grid-cols-3 gap-2 xl:grid-cols-6">
        <Kpi label="Tool calls" value={data.calls.toLocaleString()} hint={`${data.tools.length} tools`} delta={line(data.calls, p?.calls, { better: "neutral" })} />
        <Kpi label="Per turn" value={data.calls_per_turn.toFixed(1)} hint={`${data.turns_with_tools} of ${turns} turns use tools`} delta={line(data.calls_per_turn, p?.calls_per_turn, { better: "down", sample: Math.min(turns, pTurns), format: (v) => v.toFixed(1) })} />
        <Kpi label="Failed" value={pct(failRate)} hint={`${data.errors.toLocaleString()} calls`} tone={rateTone(failRate)} delta={line(failRate, p && p.calls ? p.errors / p.calls : undefined, { better: "down", rate: true, sample: calls, minSample: 20, format: pct })} />
        <Kpi label="Next input +" value={tok(data.next_input_tokens)} hint="tokens tool rounds added, provider-counted" delta={line(data.next_input_tokens, p?.next_input_tokens, { better: "neutral", sample: calls, format: (v) => tok(Math.round(v)) })} />
        <Kpi label="Time in tools" value={dur(data.tool_ms)} hint={data.calls ? `${dur(data.tool_ms / data.calls)} a call` : undefined} delta={line(data.calls ? data.tool_ms / data.calls : 0, p && p.calls ? p.tool_ms / p.calls : undefined, { better: "down", sample: calls, format: (v) => `${dur(v)} a call` })} />
        <Kpi label="Searches per turn" value={data.discovery.searches_per_turn.toFixed(1)} hint={`${data.discovery.searches} searches`} tone={data.discovery.searches_per_turn >= 1 ? "text-amber-400" : undefined} delta={line(data.discovery.searches_per_turn, p?.discovery.searches_per_turn, { better: "down", sample: Math.min(turns, pTurns), format: (v) => v.toFixed(1) })} />
      </div>

      <div className="grid gap-3 lg:grid-cols-[minmax(0,3fr)_minmax(0,2fr)]">
        <section className="overflow-hidden rounded-xl border border-border bg-card">
          <h2 className="border-b border-border/60 px-3 py-2 text-sm font-medium">What to look at first{data.findings.length > 0 && <span className="ml-1.5 font-mono text-xs text-muted-foreground">{data.findings.length}</span>}</h2>
          <Findings findings={data.findings} onTool={openTool} />
        </section>
        <section className="flex flex-col rounded-xl border border-border bg-card px-3 pb-2 pt-2">
          <div className="flex items-baseline justify-between">
            <h2 className="text-sm font-medium">Tool calls over time</h2>
            <span className="flex items-center gap-3 text-xs text-muted-foreground">
              <span className="inline-flex items-center gap-1"><i className="h-2 w-2 rounded-sm bg-primary" />calls</span>
              <span className="inline-flex items-center gap-1"><i className="h-2 w-2 rounded-sm bg-destructive" />failed</span>
              <span>per {data.bucket}</span>
            </span>
          </div>
          <TrendChart points={data.trend} bucket={data.bucket} className="mt-1 flex-1" />
        </section>
      </div>

      <section className="overflow-hidden rounded-xl border border-border bg-card">
        <div role="tablist" aria-label="Tools views" className="flex gap-4 border-b border-border/60 px-3">
          {([["tools", `Every tool`, data.tools.length], ["discovery", "Discovery", data.discovery.searches]] as const).map(([id, label, n]) => (
            <button key={id} type="button" role="tab" aria-selected={tab === id} onClick={() => setTab(id)} className={cn("-mb-px border-b-2 py-2 text-sm", tab === id ? "border-primary text-foreground" : "border-transparent text-muted-foreground hover:text-foreground")}>
              {label} <span className="font-mono text-xs text-muted-foreground">{n}</span>
            </button>
          ))}
          {!data.complete && <span className="ml-auto self-center text-xs text-muted-foreground">latest {data.spans.toLocaleString()} calls of the window</span>}
        </div>
        {tab === "tools" ? <ToolTable tools={data.tools} onTool={openTool} /> : <Discovery d={data.discovery} turns={turns} />}
      </section>

      <Sheet open={!!tool} onOpenChange={(open) => !open && openTool("")}>
        <SheetContent side="right" className="w-full overflow-y-auto sm:max-w-2xl">
          {tool && (
            <>
              <SheetHeader className="mb-4">
                <SheetTitle className="break-all font-mono text-base">{tool.name}</SheetTitle>
              </SheetHeader>
              <ToolDetail tool={tool} bucket={data.bucket} period={period} />
            </>
          )}
        </SheetContent>
      </Sheet>
    </div>
  );
}
