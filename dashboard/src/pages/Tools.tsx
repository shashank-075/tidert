import { useState } from "react";
import { Link, useSearchParams } from "react-router-dom";
import { PageContainer, SectionHeader } from "@/components/admin/Primitives";
import { TabbedCard, TabCount } from "@/components/admin/TabbedCard";
import { TableEmpty, TableError, TableLoading } from "@/components/admin/TableStates";
import { Paged } from "@/components/admin/Paged";
import { SortHeader } from "@/components/admin/SortHeader";
import { useSort, useSorted } from "@/lib/sort";
import { TableScroll } from "@/components/ui/table-scroll";
import { tracesDisabled, useTraceStats, type StepStats } from "@/lib/api/traces";
import { dur, usd } from "@/lib/traces/format";
import { cn } from "@/lib/utils";

const WINDOWS = [
  { label: "Last 24 hours", hours: 24 },
  { label: "Last 7 days", hours: 24 * 7 },
  { label: "Last 30 days", hours: 24 * 30 },
];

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

function StatsTable({ rows: input, kind, hours }: { rows: StepStats[]; kind: "tool" | "model"; hours: number }) {
  const [sort, onSort] = useSort<StatKey>({ key: "calls", dir: "desc" });
  const rows = useSorted(input, sort, statValue);
  if (!rows.length) return <TableEmpty title={`No ${kind} call in this window`} description="Calls appear here once traces are stored." />;
  const link = (r: StepStats, failed = false) => `/traces?hours=${hours}&${kind}=${encodeURIComponent(r.name)}${failed && kind === "tool" ? "&tool_failed=true" : ""}`;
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

/** Every tool and model the agents called, from the stored traces: how often, how often it failed, how long it took, and its most frequent error. */
export default function Tools() {
  const [params, setParams] = useSearchParams();
  const hours = Number(params.get("hours") ?? 24 * 7);
  const q = useTraceStats(hours);
  const [tab, setTab] = useState("tools");
  const failing = (q.data?.tools ?? []).filter((t) => t.errors > 0).length;
  return (
    <PageContainer>
      <SectionHeader
        title="Tools"
        description="How each tool and model behaves, from the stored traces."
        action={
          <div className="flex flex-col gap-1">
            <label htmlFor="tools-window" className="font-mono text-[10px] uppercase tracking-wider text-muted-foreground">window</label>
            <select id="tools-window" value={hours} onChange={(e) => setParams({ hours: e.target.value }, { replace: true })} className="h-8 rounded-md border border-input bg-background px-2 font-mono text-xs">
              {WINDOWS.map((w) => <option key={w.hours} value={w.hours}>{w.label}</option>)}
            </select>
          </div>
        }
      />
      {q.isLoading ? (
        <TableLoading rows={8} />
      ) : tracesDisabled(q.error) ? (
        <TableEmpty title="Traces are not stored on this gateway" description="Tool statistics come from the stored traces (TIDE_GATEWAY_TRACES)." />
      ) : q.error ? (
        <TableError title="Could not load the tool statistics" onRetry={() => q.refetch()} />
      ) : (
        <>
          <TabbedCard
            label="Tools and models"
            value={tab}
            onValueChange={setTab}
            tabs={[
              { value: "tools", label: "Tools", badge: <TabCount value={q.data?.tools.length ?? 0} tone={failing ? "warning" : "muted"} />, content: <StatsTable rows={q.data?.tools ?? []} kind="tool" hours={q.data?.hours ?? hours} />, flush: true },
              { value: "models", label: "Models", badge: <TabCount value={q.data?.models.length ?? 0} />, content: <StatsTable rows={q.data?.models ?? []} kind="model" hours={q.data?.hours ?? hours} />, flush: true },
            ]}
          />
          {q.data && !q.data.complete && <p className="mt-2 text-xs text-muted-foreground">Computed on the latest {q.data.spans.toLocaleString()} calls of the window.</p>}
        </>
      )}
    </PageContainer>
  );
}
