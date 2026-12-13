import { useMemo } from "react";
import { Link } from "react-router-dom";
import { Bot, Cpu, Server, Wrench } from "lucide-react";
import { Paged } from "@/components/admin/Paged";
import { SortHeader } from "@/components/admin/SortHeader";
import { TableEmpty, TableError, TableLoading } from "@/components/admin/TableStates";
import { useTraceFailures, type FailureCause } from "@/lib/api/traces";
import { GatewayApiError } from "@/lib/api/client";
import { useSort, useSorted } from "@/lib/sort";

const KIND = {
  tool: { icon: Wrench, label: "Tool" },
  model: { icon: Cpu, label: "Model" },
  agent: { icon: Bot, label: "Agent" },
  runtime: { icon: Server, label: "Runtime" },
} as const;

function ago(ns: number): string {
  const s = Math.max(0, (Date.now() - ns / 1e6) / 1000);
  if (s < 90) return "just now";
  if (s < 5400) return `${Math.round(s / 60)} min ago`;
  if (s < 129600) return `${Math.round(s / 3600)} h ago`;
  return `${Math.round(s / 86400)} days ago`;
}

function Days({ perDay, hours }: { perDay: Record<string, number>; hours: number }) {
  const days = Math.min(30, Math.max(1, Math.ceil(hours / 24)));
  const bars = Array.from({ length: days }, (_, i) => {
    const d = new Date(Date.now() - (days - 1 - i) * 86400000).toISOString().slice(0, 10);
    return { d, n: perDay[d] ?? 0 };
  });
  const top = Math.max(1, ...bars.map((b) => b.n));
  return (
    <span className="inline-flex h-5 items-end gap-px" aria-label="Failures per day">
      {bars.map((b) => <i key={b.d} title={`${b.d}: ${b.n}`} className="w-1 rounded-sm bg-destructive/70" style={{ height: `${b.n ? Math.max(12, (b.n / top) * 100) : 4}%`, opacity: b.n ? 1 : 0.25 }} />)}
    </span>
  );
}

function tracesLink(c: FailureCause, hours: number): string {
  const p = new URLSearchParams({ hours: String(hours) });
  if (c.kind === "tool") {
    p.set("tool", c.step);
    p.set("tool_failed", "true");
  }
  if (c.message && c.message !== "no reason recorded") p.set("error", c.message);
  return `/traces?${p.toString()}`;
}

/** Why the failures did not load, in words: a gateway older than this list answers 404, or reads "failures" as a trace id. */
export function whyNoFailures(err: unknown): string {
  if (err instanceof GatewayApiError && (err.status === 404 || err.status === 405 || (err.status === 400 && /trace id/i.test(err.message))))
    return "This gateway does not list failures yet. Update it to a version that serves /admin/traces/failures.";
  return err instanceof Error && err.message ? err.message : "The gateway did not answer.";
}

type Key = "count" | "traces" | "sessions" | "users" | "last" | "step";

/** What fails, grouped by cause: how often, for how many conversations and users, since when, and the traces to open. */
export function FailuresView({ hours }: { hours: number }) {
  const q = useTraceFailures(hours);
  const [sort, onSort] = useSort<Key>({ key: "count", dir: "desc" });
  const causes = useSorted(q.data?.causes ?? [], sort, (c, k) => (k === "last" ? c.last_ns : k === "step" ? c.step : c[k]));
  const total = useMemo(() => (q.data?.causes ?? []).reduce((n, c) => n + c.count, 0), [q.data]);
  if (q.isLoading) return <TableLoading rows={6} />;
  if (q.error) return <TableError title="Could not load the failures" description={whyNoFailures(q.error)} onRetry={() => q.refetch()} />;
  if (!causes.length) return <TableEmpty title="Nothing failed in this window" description="Every failed tool, model call and agent turn appears here, grouped by its reason." />;
  return (
    <div className="overflow-hidden rounded-xl border border-border bg-card">
      <div className="flex items-baseline justify-between border-b border-border px-4 py-2.5 text-xs text-muted-foreground">
        <span><span className="font-medium text-foreground">{total.toLocaleString()}</span> failed steps · {causes.length} {causes.length === 1 ? "cause" : "causes"}</span>
        {!q.data?.complete && <span>The most recent {q.data?.spans.toLocaleString()} failures</span>}
      </div>
      <Paged rows={causes}>{(page) => (
        <table className="w-full text-sm">
          <thead className="text-left text-xs text-muted-foreground">
            <tr className="border-b border-border">
              <SortHeader label="What failed" sortKey="step" sort={sort} onSort={onSort} />
              <th className="px-3 py-2 font-normal">Why</th>
              <SortHeader label="Times" sortKey="count" sort={sort} onSort={onSort} align="right" />
              <SortHeader label="Traces" sortKey="traces" sort={sort} onSort={onSort} align="right" />
              <SortHeader label="Conversations" sortKey="sessions" sort={sort} onSort={onSort} align="right" />
              <SortHeader label="Users" sortKey="users" sort={sort} onSort={onSort} align="right" />
              <th className="px-3 py-2 font-normal">Per day</th>
              <SortHeader label="Last" sortKey="last" sort={sort} onSort={onSort} align="right" />
              <th className="px-3 py-2" />
            </tr>
          </thead>
          <tbody>
            {page.map((c) => {
              const K = KIND[c.kind] ?? KIND.runtime;
              return (
                <tr key={`${c.kind}|${c.step}|${c.code}|${c.message}`} className="border-b border-border/60 align-top hover:bg-muted/30">
                  <td className="max-w-[220px] px-3 py-2.5">
                    <span className="flex items-center gap-1.5"><K.icon className="h-3.5 w-3.5 flex-none text-muted-foreground" aria-label={K.label} /><span className="truncate font-mono text-xs">{c.step}</span></span>
                  </td>
                  <td className="max-w-[420px] px-3 py-2.5">
                    {c.code && <span className="mr-1.5 rounded border border-destructive/40 px-1.5 font-mono text-[11px] text-destructive">{c.code}</span>}
                    <span className={c.message === "no reason recorded" ? "italic text-muted-foreground" : ""}>{c.message}</span>
                  </td>
                  <td className="px-3 py-2.5 text-right font-medium tabular-nums">{c.count.toLocaleString()}</td>
                  <td className="px-3 py-2.5 text-right tabular-nums">{c.traces}</td>
                  <td className="px-3 py-2.5 text-right tabular-nums">{c.sessions}</td>
                  <td className="px-3 py-2.5 text-right tabular-nums">{c.users}</td>
                  <td className="px-3 py-2.5"><Days perDay={c.per_day} hours={hours} /></td>
                  <td className="whitespace-nowrap px-3 py-2.5 text-right text-xs text-muted-foreground" title={new Date(c.last_ns / 1e6).toLocaleString()}>{ago(c.last_ns)}</td>
                  <td className="whitespace-nowrap px-3 py-2.5 text-right text-xs">
                    <Link to={`/traces/${c.recent_traces[0]}`} className="text-primary hover:underline">Latest</Link>
                    <span className="mx-1.5 text-muted-foreground">·</span>
                    <Link to={tracesLink(c, hours)} className="text-primary hover:underline">All traces</Link>
                  </td>
                </tr>
              );
            })}
          </tbody>
        </table>
      )}</Paged>
    </div>
  );
}
