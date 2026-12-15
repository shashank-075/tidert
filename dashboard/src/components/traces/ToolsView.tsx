import { ago, when } from "@/lib/traces/when";
import { Link } from "react-router-dom";
import { TableEmpty, TableError, TableLoading } from "@/components/admin/TableStates";
import { Paged } from "@/components/admin/Paged";
import { SortHeader } from "@/components/admin/SortHeader";
import { useSort, useSorted } from "@/lib/sort";
import { TableScroll } from "@/components/ui/table-scroll";
import { tracesDisabled, useTraceStats, type StepStats } from "@/lib/api/traces";
import { dur, usd } from "@/lib/traces/format";
import { cn } from "@/lib/utils";
import { ToolInsightsView } from "./ToolInsightsView";
import { periodParams, type Period } from "@/lib/period";


function Rate({ errors, calls }: { errors: number; calls: number }) {
  const r = calls ? errors / calls : 0;
  return (
    <div className="flex items-center gap-2">
      <div className="h-1.5 w-20 overflow-hidden rounded-full bg-muted">
        <div className={cn("h-full rounded-full", r >= 0.2 ? "bg-destructive" : r > 0 ? "bg-amber-400" : "bg-emerald-500")} style={{ width: `${Math.max(r * 100, r > 0 ? 4 : 0)}%` }} />
      </div>
      <span className={cn("w-12 text-right tabular-nums", r >= 0.2 ? "text-destructive" : r > 0 ? "text-amber-400" : "text-muted-foreground")}>{Math.round(r * 100)}%</span>
    </div>
  );
}

type StatKey = "name" | "calls" | "failed" | "p50" | "p95" | "max" | "cost";

function statValue(r: StepStats, k: StatKey): number | string {
  switch (k) {
    case "name": return r.name;
    case "calls": return r.calls;
    case "failed": return r.calls ? r.errors / r.calls : 0;
    case "p50": return r.p50_ms;
    case "p95": return r.p95_ms;
    case "max": return r.max_ms;
    default: return r.cost_usd;
  }
}

function StatsTable({ rows: input, kind, period }: { rows: StepStats[]; kind: "tool" | "model"; period: Period }) {
  const [sort, onSort] = useSort<StatKey>({ key: "calls", dir: "desc" });
  const rows = useSorted(input, sort, statValue);
  if (!rows.length) return <TableEmpty title={`No ${kind} call in this window`} description="Calls appear here once traces are stored." />;
  const link = (r: StepStats, failed = false) => `/traces?${periodParams(period)}&${kind}=${encodeURIComponent(r.name)}${failed && kind === "tool" ? "&tool_failed=true" : ""}`;
  return (
    <Paged rows={rows}>{(page) => (
      <TableScroll surface={false}>
        <table className="w-full text-sm">
          <thead className="text-left text-xs text-muted-foreground">
            <tr className="border-b border-border">
              <SortHeader label={kind === "tool" ? "Tool" : "Model"} sortKey="name" sort={sort} onSort={onSort} />
              <SortHeader label="Calls" sortKey="calls" sort={sort} onSort={onSort} align="right" />
              <SortHeader label="Failed" sortKey="failed" sort={sort} onSort={onSort} />
              <SortHeader label="p50" sortKey="p50" sort={sort} onSort={onSort} align="right" />
              <SortHeader label="p95" sortKey="p95" sort={sort} onSort={onSort} align="right" />
              <SortHeader label="Slowest" sortKey="max" sort={sort} onSort={onSort} align="right" />
              {kind === "model" && <SortHeader label="Cost" sortKey="cost" sort={sort} onSort={onSort} align="right" />}
              <th className="px-3 py-2 font-normal">Most frequent error</th>
              <th className="px-3 py-2" />
            </tr>
          </thead>
          <tbody>
            {page.map((r) => (
              <tr key={r.name} className="border-b border-border/60 align-top hover:bg-muted/40">
                <td className="px-3 py-2.5 font-mono text-xs">{r.name}</td>
                <td className="px-3 py-2.5 text-right tabular-nums">{r.calls.toLocaleString()}</td>
                <td className="px-3 py-2.5"><Rate errors={r.errors} calls={r.calls} /></td>
                <td className="px-3 py-2.5 text-right tabular-nums">{dur(r.p50_ms)}</td>
                <td className="px-3 py-2.5 text-right tabular-nums">{dur(r.p95_ms)}</td>
                <td className="px-3 py-2.5 text-right tabular-nums text-muted-foreground">{dur(r.max_ms)}</td>
                {kind === "model" && <td className="px-3 py-2.5 text-right tabular-nums">{usd(r.cost_usd)}</td>}
                <td className="max-w-[360px] px-3 py-2.5">
                  {r.top_errors[0] ? (
                    <Link to={`/traces/${r.top_errors[0].trace_id}`} className="group block" title="Open a trace where it happened">
                      <span className="mr-1.5 rounded-full bg-destructive/15 px-1.5 font-mono text-[11px] text-destructive">{r.top_errors[0].count}×</span>
                      <span className="text-[13px] group-hover:underline">{r.top_errors[0].message}</span>
                      {r.top_errors.length > 1 && <span className="ml-1.5 text-xs text-muted-foreground">+{r.top_errors.length - 1} other</span>}
                      {!!r.top_errors[0].last_ns && <span className="mt-0.5 block text-[11px] text-muted-foreground">last {when(r.top_errors[0].last_ns)} · {ago(r.top_errors[0].last_ns)}</span>}
                    </Link>
                  ) : (
                    <span className="text-muted-foreground">—</span>
                  )}
                </td>
                <td className="whitespace-nowrap px-3 py-2.5 text-right text-xs">
                  <Link to={link(r)} className="text-primary hover:underline">Traces</Link>
                  {kind === "tool" && r.errors > 0 && <Link to={link(r, true)} className="ml-3 text-destructive hover:underline">Failures</Link>}
                </td>
              </tr>
            ))}
          </tbody>
        </table>
      </TableScroll>
    )}</Paged>
  );
}

/** Every tool or every model the agents called in the window, from the stored traces: how often, how often it failed, how long it took, and its most frequent error. */
export function ToolsView({ kind, period, appId }: { kind: "tool" | "model"; period: Period; appId?: string }) {
  if (kind === "tool") return <ToolInsightsView period={period} appId={appId} />;
  return <ModelsView period={period} />;
}

function ModelsView({ period }: { period: Period }) {
  const kind = "model" as const;
  const q = useTraceStats(period.span);
  if (q.isLoading) return <TableLoading rows={8} />;
  if (tracesDisabled(q.error)) return <TableEmpty title="Traces are not stored on this gateway" description="Tool statistics come from the stored traces (TIDE_GATEWAY_TRACES)." />;
  if (q.error) return <TableError title="Could not load the tool statistics" onRetry={() => q.refetch()} />;
  return (
    <>
      <div className="overflow-hidden rounded-xl border border-border bg-card">
        <StatsTable rows={q.data?.models ?? []} kind={kind} period={period} />
      </div>
      {q.data && !q.data.complete && <p className="mt-2 text-xs text-muted-foreground">Computed on the latest {q.data.spans.toLocaleString()} calls of the window.</p>}
    </>
  );
}

