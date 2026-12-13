import { Fragment, useMemo, useState } from "react";
import { Link } from "react-router-dom";
import { Bot, ChevronDown, ChevronRight, Cpu, Flag, Server, Wrench } from "lucide-react";
import { cn } from "@/lib/utils";
import { FailureOccurrences } from "./FailureOccurrences";
import { SeverityBadge } from "./ProblemReport";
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
  reported: { icon: Flag, label: "Reported by the agent" },
} as const;

type Show = "all" | "failures" | "reported";
const SHOW: { id: Show; label: string }[] = [
  { id: "all", label: "All" },
  { id: "failures", label: "Failures" },
  { id: "reported", label: "Reported by the agent" },
];

function ago(ns: number): string {
  const s = Math.max(0, (Date.now() - ns / 1e6) / 1000);
  if (s < 90) return "just now";
  if (s < 5400) return `${Math.round(s / 60)} min ago`;
  if (s < 129600) return `${Math.round(s / 3600)} h ago`;
  return `${Math.round(s / 86400)} days ago`;
}

function Days({ perDay, hours, reported }: { perDay: Record<string, number>; hours: number; reported?: boolean }) {
  const days = Math.min(30, Math.max(1, Math.ceil(hours / 24)));
  const bars = Array.from({ length: days }, (_, i) => {
    const d = new Date(Date.now() - (days - 1 - i) * 86400000).toISOString().slice(0, 10);
    return { d, n: perDay[d] ?? 0 };
  });
  const top = Math.max(1, ...bars.map((b) => b.n));
  return (
    <span className="inline-flex h-5 items-end gap-px" aria-label="Failures per day">
      {bars.map((b) => <i key={b.d} title={`${b.d}: ${b.n}`} className={cn("w-1 rounded-sm", reported ? "bg-amber-500/70" : "bg-destructive/70")} style={{ height: `${b.n ? Math.max(12, (b.n / top) * 100) : 4}%`, opacity: b.n ? 1 : 0.25 }} />)}
    </span>
  );
}

function tracesLink(c: FailureCause, hours: number): string {
  const p = new URLSearchParams({ hours: String(hours) });
  if (c.kind === "reported") {
    if (c.reporter) p.set("tool", c.reporter);
    return `/traces?${p.toString()}`;
  }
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
  const [show, setShow] = useState<Show>("all");
  const [open, setOpen] = useState<string | null>(null);
  const all = q.data?.causes ?? [];
  const reportedCount = all.filter((c) => c.kind === "reported").reduce((n, c) => n + c.count, 0);
  const shown = useMemo(() => (q.data?.causes ?? []).filter((c) => show === "all" || (show === "reported") === (c.kind === "reported")), [q.data, show]);
  const causes = useSorted(shown, sort, (c, k) => (k === "last" ? c.last_ns : k === "step" ? c.step : c[k]));
  const failedCount = useMemo(() => (q.data?.causes ?? []).filter((c) => c.kind !== "reported").reduce((n, c) => n + c.count, 0), [q.data]);
  if (q.isLoading) return <TableLoading rows={6} />;
  if (q.error) return <TableError title="Could not load the failures" description={whyNoFailures(q.error)} onRetry={() => q.refetch()} />;
  if (!all.length) return <TableEmpty title="Nothing failed in this window" description="Every failed tool, model call and agent turn appears here, grouped by its reason, with the problems agents report themselves." />;
  return (
    <div className="overflow-hidden rounded-xl border border-border bg-card">
      <div className="flex flex-wrap items-center justify-between gap-2 border-b border-border px-4 py-2 text-xs text-muted-foreground">
        <span>
          <span className="font-medium text-foreground">{failedCount.toLocaleString()}</span> failed steps · <span className="font-medium text-foreground">{reportedCount.toLocaleString()}</span> problems reported by agents · {causes.length} {causes.length === 1 ? "cause" : "causes"}
          {!q.data?.complete && <span> · the most recent {q.data?.spans.toLocaleString()}</span>}
        </span>
        <span role="tablist" aria-label="Show" className="inline-flex rounded-md border border-border p-0.5">
          {SHOW.map((o) => (
            <button key={o.id} type="button" role="tab" aria-selected={show === o.id} onClick={() => setShow(o.id)} className={cn("rounded px-2 py-0.5", show === o.id ? "bg-muted text-foreground" : "hover:text-foreground")}>{o.label}</button>
          ))}
        </span>
      </div>
      {!causes.length ? (
        <p className="px-4 py-8 text-center text-sm text-muted-foreground">{show === "reported" ? "No agent reported a problem in this window. Agents report only when their app grants report_problem." : "Nothing failed in this window."}</p>
      ) : (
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
              const key = `${c.kind}|${c.step}|${c.code}|${c.message}`;
              const isOpen = open === key;
              return (
                <Fragment key={key}>
                <tr className="cursor-pointer border-b border-border/60 align-top hover:bg-muted/30" onClick={() => setOpen(isOpen ? null : key)}>
                  <td className="max-w-[220px] px-3 py-2.5">
                    <span className="flex items-center gap-1.5">
                      <button type="button" aria-expanded={isOpen} aria-label={isOpen ? "Hide each failure" : "Show each failure"} className="flex-none text-muted-foreground">
                        {isOpen ? <ChevronDown className="h-3.5 w-3.5" /> : <ChevronRight className="h-3.5 w-3.5" />}
                      </button>
                      <K.icon className="h-3.5 w-3.5 flex-none text-muted-foreground" aria-label={K.label} /><span className="truncate font-mono text-xs">{c.step}</span>
                    </span>
                  </td>
                  <td className="max-w-[420px] px-3 py-2.5">
                    {c.kind === "reported" ? <span className="mr-1.5"><SeverityBadge severity={c.code} /></span> : c.code && <span className="mr-1.5 rounded border border-destructive/40 px-1.5 font-mono text-[11px] text-destructive">{c.code}</span>}
                    <span className={c.message === "no reason recorded" ? "italic text-muted-foreground" : ""}>{c.message}</span>
                    {c.kind === "reported" && (
                      <span className="mt-1 block space-y-0.5 text-xs text-muted-foreground">
                        {c.tried && <span className="block"><span className="text-foreground/70">Trying to</span> {c.tried}</span>}
                        {c.blocker && <span className="block"><span className="text-foreground/70">Blocked by</span> {c.blocker}</span>}
                        {c.needs && <span className="block"><span className="text-foreground/70">Needs</span> {c.needs}</span>}
                      </span>
                    )}
                  </td>
                  <td className="px-3 py-2.5 text-right font-medium tabular-nums">{c.count.toLocaleString()}</td>
                  <td className="px-3 py-2.5 text-right tabular-nums">{c.traces}</td>
                  <td className="px-3 py-2.5 text-right tabular-nums">{c.sessions}</td>
                  <td className="px-3 py-2.5 text-right tabular-nums">{c.users}</td>
                  <td className="px-3 py-2.5"><Days perDay={c.per_day} hours={hours} reported={c.kind === "reported"} /></td>
                  <td className="whitespace-nowrap px-3 py-2.5 text-right text-xs text-muted-foreground" title={new Date(c.last_ns / 1e6).toLocaleString()}>{ago(c.last_ns)}</td>
                  <td className="whitespace-nowrap px-3 py-2.5 text-right text-xs">
                    <Link to={`/traces/${c.recent_traces[0]}`} onClick={(e) => e.stopPropagation()} className="text-primary hover:underline">Latest</Link>
                    <span className="mx-1.5 text-muted-foreground">·</span>
                    <Link to={tracesLink(c, hours)} onClick={(e) => e.stopPropagation()} className="text-primary hover:underline">All traces</Link>
                  </td>
                </tr>
                {isOpen && <tr><td colSpan={9} className="p-0"><FailureOccurrences cause={c} hours={hours} /></td></tr>}
                </Fragment>
              );
            })}
          </tbody>
        </table>
      )}</Paged>
      )}
    </div>
  );
}
