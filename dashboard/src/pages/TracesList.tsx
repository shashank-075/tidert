import { useState } from "react";
import { Link, useSearchParams } from "react-router-dom";
import { PageContainer, SectionHeader } from "@/components/admin/Primitives";
import { TableEmpty, TableError, TableLoading } from "@/components/admin/TableStates";
import { Button } from "@/components/ui/button";
import { Pager } from "@/components/admin/Pager";
import { SearchPicker } from "@/components/admin/SearchPicker";
import { TraceSearch, TraceSearchButton } from "@/components/traces/TraceSearch";
import { ToolsView } from "@/components/traces/ToolsView";
import { FailuresView } from "@/components/traces/FailuresView";
import { stateOf } from "@/lib/traces/failure-state";
import { FeedbackView } from "@/components/traces/FeedbackView";
import { useFeedbackSummary } from "@/lib/api/feedback";
import { useUsageByApp, useUsageSessionsList } from "@/lib/api/usage";
import { useUserDirectory } from "@/lib/api/auth";
import { TableScroll } from "@/components/ui/table-scroll";
import { tracesDisabled, useTraceFailures, useTraceStats, useTraces } from "@/lib/api/traces";
import { cn } from "@/lib/utils";
import { dur, usd } from "@/lib/traces/format";

const VIEWS = [
  { value: "messages", label: "Messages" },
  { value: "tools", label: "Tools" },
  { value: "models", label: "Models" },
  { value: "failures", label: "Failures" },
  { value: "feedback", label: "Feedback" },
] as const;

function windowsUpTo(retentionDays: number | undefined): { label: string; hours: number }[] {
  const forever = retentionDays === 0;
  const kept = forever ? Infinity : retentionDays && retentionDays > 0 ? retentionDays : 7;
  const out = [
    { label: "Last hour", hours: 1 },
    { label: "Last 24 hours", hours: 24 },
    ...[7, 30, 90, 365].filter((d) => d < kept).map((d) => ({ label: d === 365 ? "Last year" : `Last ${d} days`, hours: d * 24 })),
  ];
  out.push(forever ? { label: "All time (kept forever)", hours: 100 * 365 * 24 } : { label: `Everything kept (${kept} days)`, hours: (kept as number) * 24 });
  return out;
}

/**
 * Every stored trace, newest first: one per user message, with its sub-agents,
 * tools and model calls. Empty unless the gateway runs with TIDE_GATEWAY_TRACES.
 */
export default function TracesList() {
  const [params, setParams] = useSearchParams();
  const appId = params.get("app_id") ?? "";
  const sessionId = params.get("session_id") ?? "";
  const userId = params.get("user_id") ?? "";
  const errorsOnly = params.get("errors") === "true";
  const hours = Number(params.get("hours") ?? 24);
  const [cursors, setCursors] = useState<string[]>([""]);
  const search = {
    tool: params.get("tool") ?? undefined,
    toolFailed: params.get("tool_failed") === "true",
    model: params.get("model") ?? undefined,
    errorText: params.get("error") ?? undefined,
    minCostUsd: Number(params.get("min_cost")) || undefined,
    minDurationMs: Number(params.get("min_duration_ms")) || undefined,
  };
  const q = useTraces({ appId, sessionId, userId, errorsOnly, hours, ...search }, cursors[cursors.length - 1] || undefined);
  const days = Math.max(1, Math.ceil(hours / 24));
  const apps = useUsageByApp(days, 200);
  const sessions = useUsageSessionsList(days, 200, userId || undefined, appId || undefined);
  const users = useUserDirectory();
  const appOptions = (apps.data?.apps ?? []).map((a) => ({ value: a.app_id, label: a.app_id }));
  const userOptions = Array.from(users.data?.entries() ?? [])
    .map(([id, u]) => ({ value: id, label: u.email || u.display_name || id }))
    .sort((a, b) => a.label.localeCompare(b.label));
  const [searchOpen, setSearchOpen] = useState(() => ["tool", "model", "error", "min_cost", "min_duration_ms"].some((k) => params.get(k)));
  const view = (params.get("view") ?? "messages") as "messages" | "tools" | "models" | "failures" | "feedback";
  const toolStats = useTraceStats(hours);
  const failingTools = (toolStats.data?.tools ?? []).filter((t) => t.errors > 0).length;
  const failures = useTraceFailures(hours);
  const openCauses = (failures.data?.causes ?? []).filter((c) => stateOf(c) === "open");
  const failedSteps = openCauses.filter((c) => c.kind !== "reported").reduce((n, c) => n + c.count, 0);
  const reportedProblems = openCauses.filter((c) => c.kind === "reported").reduce((n, c) => n + c.count, 0);
  const toReview = useFeedbackSummary(hours).data?.summary.to_review ?? 0;
  const pick = (k: string, v: string, clears: string[] = []) => {
    const next = new URLSearchParams(params);
    if (v) next.set(k, v);
    else next.delete(k);
    for (const c of clears) next.delete(c);
    setParams(next, { replace: true });
    setCursors([""]);
  };
  const sessionOptions = (sessions.data?.sessions ?? [])
    .filter((x) => !x.session_id.includes("::"))
    .map((x) => {
      const who = x.user_id ? users.data?.get(x.user_id)?.email || x.user_id : "unknown user";
      const when = x.last_seen_at ? new Date(x.last_seen_at).toLocaleString() : "";
      return { value: x.session_id, label: `${who} · ${when} · ${usd(x.cost_usd)} · ${x.session_id.slice(0, 8)}` };
    });

  const set = (k: string, v: string) => {
    const next = new URLSearchParams(params);
    if (v) next.set(k, v);
    else next.delete(k);
    setParams(next, { replace: true });
    setCursors([""]);
  };

  return (
    <PageContainer>
      <SectionHeader label="Traces" />
      <div role="tablist" aria-label="Traces views" className="mb-4 flex gap-5 border-b border-border">
        {VIEWS.map((v) => (
          <button
            key={v.value}
            type="button"
            role="tab"
            aria-selected={view === v.value}
            onClick={() => pick("view", v.value === "messages" ? "" : v.value)}
            className={cn("-mb-px inline-flex items-center gap-2 border-b-2 px-0 py-2.5 text-sm font-medium", view === v.value ? "border-primary text-foreground" : "border-transparent text-muted-foreground hover:text-foreground")}
          >
            {v.label}
            {v.value === "tools" && failingTools > 0 && <span className="rounded-full bg-amber-500/15 px-1.5 font-mono text-[10px] text-amber-400">{failingTools} failing</span>}
            {v.value === "feedback" && toReview > 0 && <span className="rounded-full bg-amber-500/15 px-1.5 font-mono text-[10px] text-amber-400">{toReview} to review</span>}
            {v.value === "failures" && failedSteps > 0 && <span className="rounded-full bg-destructive/15 px-1.5 font-mono text-[10px] text-destructive">{failedSteps.toLocaleString()}</span>}
            {v.value === "failures" && reportedProblems > 0 && <span title="Problems reported by agents" className="rounded-full bg-amber-500/15 px-1.5 font-mono text-[10px] text-amber-400">{reportedProblems.toLocaleString()}</span>}
          </button>
        ))}
      </div>
      {view !== "messages" ? (
        <>
          <div className="mb-3 flex flex-wrap items-end gap-2">
            <div className="flex flex-col gap-1">
              <label htmlFor="traces-window" className="font-mono text-[10px] uppercase tracking-wider text-muted-foreground">window</label>
              <select id="traces-window" value={hours} onChange={(e) => set("hours", e.target.value)} className="h-8 w-56 rounded-md border border-input bg-background px-2 font-mono text-xs">
                {windowsUpTo(q.data?.retention_days).map((w) => <option key={w.hours} value={w.hours}>{w.label}</option>)}
              </select>
            </div>
          </div>
          {view === "failures" ? <FailuresView hours={hours} /> : view === "feedback" ? <FeedbackView hours={hours} /> : <ToolsView kind={view === "tools" ? "tool" : "model"} hours={hours} />}
        </>
      ) : (
      <>
      <div className="mb-3 flex flex-wrap items-end gap-2">
        <SearchPicker width="w-44" label="user" placeholder="Any user" options={userOptions} value={userId} onSelect={(v) => pick("user_id", v, ["session_id"])} />
        <SearchPicker width="w-44" label="app" placeholder="Any app" options={appOptions} value={appId} onSelect={(v) => pick("app_id", v, ["session_id"])} />
        <SearchPicker width="w-44" label="session" placeholder="Any session" options={sessionOptions} value={sessionId} onSelect={(v) => set("session_id", v)} />
        <div className="flex flex-col gap-1">
          <label htmlFor="traces-window" className="font-mono text-[10px] uppercase tracking-wider text-muted-foreground">window</label>
          <select id="traces-window" value={hours} onChange={(e) => set("hours", e.target.value)} className="h-8 w-40 rounded-md border border-input bg-background px-2 font-mono text-xs">
            {windowsUpTo(q.data?.retention_days).map((w) => <option key={w.hours} value={w.hours}>{w.label}</option>)}
          </select>
        </div>
        <div className="flex flex-col gap-1">
          <span aria-hidden className="font-mono text-[10px] uppercase tracking-wider text-muted-foreground">status</span>
          <Button type="button" variant={errorsOnly ? "default" : "outline"} aria-pressed={errorsOnly} onClick={() => set("errors", errorsOnly ? "" : "true")} className="h-8 px-3 font-mono text-xs font-normal">
            With errors
          </Button>
        </div>
        <TraceSearchButton params={params} open={searchOpen} onToggle={() => setSearchOpen((o) => !o)} onClear={() => { const next = new URLSearchParams(params); for (const k of ["tool", "tool_failed", "model", "error", "min_cost", "min_duration_ms"]) next.delete(k); setParams(next, { replace: true }); setCursors([""]); }} />
      </div>

      <TraceSearch params={params} hours={hours} open={searchOpen} onChange={(k, v) => pick(k, v, k === "tool" && !v ? ["tool_failed"] : [])} />

      {q.isLoading ? (
        <TableLoading rows={8} />
      ) : tracesDisabled(q.error) ? (
        <TableEmpty
          title="Traces are not stored on this gateway"
          description="Set TIDE_GATEWAY_TRACES=true on the gateway and point the runtime's OTEL_EXPORTER_OTLP_ENDPOINT at it. See Deployment › Traces and sessions in the dashboard."
        />
      ) : q.error ? (
        <TableError title="Could not load traces" onRetry={() => q.refetch()} />
      ) : !q.data?.items.length ? (
        <TableEmpty title="No trace in this window" description="Traces appear here a few seconds after a message is answered." />
      ) : (
        <>
          <TableScroll maxHeight="640px">
            <table className="w-full text-sm">
              <thead className="sticky top-0 z-10 bg-card/95 text-left text-xs text-muted-foreground backdrop-blur">
                <tr>
                  <th className="px-3 py-2 font-normal">Started</th>
                  <th className="px-3 py-2 font-normal">Trace</th>
                  <th className="px-3 py-2 font-normal">User</th>
                  <th className="px-3 py-2 font-normal">App</th>
                  <th className="px-3 py-2 font-normal">Session</th>
                  <th className="px-3 py-2 text-right font-normal">Duration</th>
                  <th className="px-3 py-2 text-right font-normal">Steps</th>
                  <th className="px-3 py-2 text-right font-normal">Errors</th>
                  <th className="px-3 py-2 text-right font-normal">Cost</th>
                </tr>
              </thead>
              <tbody>
                {q.data.items.map((t) => (
                  <tr key={t.trace_id} className="border-t border-border hover:bg-muted/40">
                    <td className="whitespace-nowrap px-3 py-2 tabular-nums text-muted-foreground">{new Date(t.start_ns / 1e6).toLocaleString()}</td>
                    <td className="px-3 py-2">
                      <Link to={`/traces/${t.trace_id}`} className="text-primary hover:underline">{t.name}</Link>
                      <span className="ml-2 font-mono text-[11px] text-muted-foreground">{t.trace_id.slice(0, 8)}</span>
                    </td>
                    <td className="px-3 py-2">{t.user_id ? <button type="button" onClick={() => pick("user_id", t.user_id!, ["session_id"])} className="max-w-[220px] truncate text-left hover:underline" title="Show only this user's traces">{users.data?.get(t.user_id)?.email || users.data?.get(t.user_id)?.display_name || t.user_id}</button> : "—"}</td>
                    <td className="px-3 py-2">{t.app_id ? <Link to={`/apps/${encodeURIComponent(t.app_id)}`} className="hover:underline">{t.app_id}</Link> : "—"}</td>
                    <td className="px-3 py-2 font-mono text-xs">{t.session_id ? <Link to={`/sessions/${encodeURIComponent(t.session_id)}`} className="hover:underline">{t.session_id.slice(0, 12)}</Link> : "—"}</td>
                    <td className="px-3 py-2 text-right tabular-nums">{dur((t.end_ns - t.start_ns) / 1e6)}</td>
                    <td className="px-3 py-2 text-right tabular-nums">{t.spans}</td>
                    <td className={`px-3 py-2 text-right tabular-nums ${t.errors ? "text-destructive" : ""}`}>{t.errors}</td>
                    <td className="px-3 py-2 text-right tabular-nums">{usd(t.cost_usd)}</td>
                  </tr>
                ))}
              </tbody>
            </table>
          </TableScroll>
          <Pager
            page={cursors.length}
            label={`${q.data.items.length} traces`}
            hasPrevious={cursors.length > 1}
            hasNext={q.data.has_more}
            loading={q.isFetching}
            onPrevious={() => setCursors((c) => c.slice(0, -1))}
            onNext={() => q.data?.next_cursor && setCursors((c) => [...c, q.data!.next_cursor!])}
          />
        </>
      )}
      </>
      )}
    </PageContainer>
  );
}
