import { useState } from "react";
import { Link, useSearchParams } from "react-router-dom";
import { PageContainer, SectionHeader } from "@/components/admin/Primitives";
import { TableEmpty, TableError, TableLoading } from "@/components/admin/TableStates";
import { Button } from "@/components/ui/button";
import { Pager } from "@/components/admin/Pager";
import { SearchPicker } from "@/components/admin/SearchPicker";
import { useUsageByApp, useUsageSessionsList } from "@/lib/api/usage";
import { useUserDirectory } from "@/lib/api/auth";
import { TableScroll } from "@/components/ui/table-scroll";
import { tracesDisabled, useTraces } from "@/lib/api/traces";
import { dur, usd } from "@/lib/traces/format";

const WINDOWS = [
  { label: "Last hour", hours: 1 },
  { label: "Last 24 hours", hours: 24 },
  { label: "Last 7 days", hours: 24 * 7 },
];

/**
 * Every stored trace, newest first: one per user message, with its sub-agents,
 * tools and model calls. Empty unless the gateway runs with TIDE_GATEWAY_TRACES.
 */
export default function TracesList() {
  const [params, setParams] = useSearchParams();
  const appId = params.get("app_id") ?? "";
  const sessionId = params.get("session_id") ?? "";
  const errorsOnly = params.get("errors") === "true";
  const hours = Number(params.get("hours") ?? 24);
  const [cursors, setCursors] = useState<string[]>([""]);
  const q = useTraces({ appId, sessionId, errorsOnly, hours }, cursors[cursors.length - 1] || undefined);
  const days = Math.max(1, Math.ceil(hours / 24));
  const apps = useUsageByApp(days, 200);
  const sessions = useUsageSessionsList(days, 200, undefined, appId || undefined);
  const users = useUserDirectory();
  const appOptions = (apps.data?.apps ?? []).map((a) => ({ value: a.app_id, label: a.app_id }));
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
      <SectionHeader eyebrow="observability" title="Traces" description="One trace per user message: the agent, its sub-agents, every tool and every model call with its cost." />
      <div className="mb-4 flex flex-wrap items-center gap-2">
        <SearchPicker label="app" placeholder="Any app" options={appOptions} value={appId} onSelect={(v) => { const next = new URLSearchParams(params); if (v) next.set("app_id", v); else next.delete("app_id"); next.delete("session_id"); setParams(next, { replace: true }); setCursors([""]); }} />
        <SearchPicker label="session" placeholder="Any session" options={sessionOptions} value={sessionId} onSelect={(v) => set("session_id", v)} />
        <select aria-label="Time window" value={hours} onChange={(e) => set("hours", e.target.value)} className="h-9 rounded-md border border-border bg-background px-2 text-sm">
          {WINDOWS.map((w) => <option key={w.hours} value={w.hours}>{w.label}</option>)}
        </select>
        <Button type="button" variant={errorsOnly ? "default" : "outline"} size="sm" aria-pressed={errorsOnly} onClick={() => set("errors", errorsOnly ? "" : "true")}>
          With errors
        </Button>
      </div>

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
    </PageContainer>
  );
}
