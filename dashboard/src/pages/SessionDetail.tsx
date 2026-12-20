import { useNavigate, useParams, Link } from "react-router-dom";
import { useState } from "react";
import { ArrowLeft, Check, Copy, Database, Network, Scissors, AlertTriangle } from "lucide-react";
import { PageContainer } from "@/components/admin/Primitives";
import { useUserDirectory } from "@/lib/api/auth";
import { dur, tok, usd } from "@/lib/traces/format";
import { cn } from "@/lib/utils";
import { Button } from "@/components/ui/button";
import { Badge } from "@/components/ui/badge";
import { CountedBadge, EstimatedBadge } from "@/components/admin/EstimatedBadge";
import { TableScroll } from "@/components/ui/table-scroll";
import { useUsageSession, errorLabel, type UsageEvent } from "@/lib/api/usage";
import { Paged } from "@/components/admin/Paged";
import { SessionAnalysis } from "@/components/traces/SessionAnalysis";
import { AddToExperiment } from "@/components/admin/AddToExperiment";
import { AddToDataset } from "@/components/admin/AddToDataset";
import { SessionConversation } from "@/components/traces/SessionConversation";

/**
 * Session timeline. Shows every dispatch that ran under one
 * X-Runtime-Session-Id, ordered by created_at. Powers the debug
 * use case: "show me what happened in session X".
 *
 * Capped at 1000 events server-side. Each row is clickable on the
 * agent_id / run_id / app_id to drill further.
 */
export default function SessionDetail() {
  const { sessionId = "" } = useParams<{ sessionId: string }>();
  const nav = useNavigate();
  const q = useUsageSession(sessionId);
  const users = useUserDirectory();
  const [copied, setCopied] = useState(false);
  const events = q.data?.events ?? [];
  const first = events.find((e) => e.user_id || e.app_id);
  const who = first?.user_id ? users.data?.get(first.user_id)?.email || users.data?.get(first.user_id)?.display_name || first.user_id : "";
  const times = events.filter((e) => e.ts).map((e) => new Date(e.ts!).getTime());
  const started = times.length ? new Date(Math.min(...times)) : null;
  const ended = times.length ? new Date(Math.max(...times)) : null;
  const cost = events.reduce((a, e) => a + e.cost_usd, 0);

  return (
    <PageContainer>
      <div className="mb-3">
        <Button variant="ghost" size="sm" onClick={() => nav(-1)}>
          <ArrowLeft className="mr-1 h-4 w-4" /> Back
        </Button>
      </div>

      <header className="mb-4">
        <h2 className="text-xl font-semibold tracking-tight">
          {who || "Session"}
          {first?.app_id && <span className="font-normal text-muted-foreground"> · {first.app_id}</span>}
        </h2>
        <div className="mt-1 flex flex-wrap items-center gap-x-3 gap-y-1 text-sm text-muted-foreground">
          {started && <span>{started.toLocaleString()}</span>}
          {started && ended && <span>{dur(ended.getTime() - started.getTime())} · {usd(cost)}</span>}
          <button
            type="button"
            onClick={() => void navigator.clipboard?.writeText(sessionId).then(() => { setCopied(true); setTimeout(() => setCopied(false), 1400); })}
            className="inline-flex items-center gap-1 font-mono text-xs hover:text-foreground"
            title="Copy the session id"
          >
            {sessionId.length > 18 ? `${sessionId.slice(0, 18)}…` : sessionId} {copied ? <Check className="h-3 w-3" /> : <Copy className="h-3 w-3" />}
          </button>
          {first?.user_id && <Link to={`/traces?user_id=${encodeURIComponent(first.user_id)}`} className="hover:text-foreground">Their traces</Link>}
          <AddToExperiment sessionId={sessionId} />
          <AddToDataset sessionId={sessionId} />
        </div>
      </header>

      {q.isLoading ? (
        <Loading />
      ) : q.error ? (
        <ErrorBox msg="Could not load this session." />
      ) : !events.length ? (
        <EmptyState />
      ) : (
        <>
          <SummaryStrip events={events} messages={q.data?.analysis?.turns.length ?? 0} />
          {q.data?.analysis && <SessionAnalysis analysis={q.data.analysis} events={events} />}
          {q.data?.truncated && (
            <p className="mb-3 mt-4 text-sm text-amber-400">This session has more calls than the gateway returns at once; the latest ones are not shown.</p>
          )}
          <SessionConversation traceIds={(q.data?.analysis?.turns ?? []).map((t) => t.trace_id).filter(Boolean)} />
          <Calls events={events} />
        </>
      )}
    </PageContainer>
  );
}

function SummaryStrip({ events, messages }: { events: UsageEvent[]; messages: number }) {
  const input = events.reduce((a, e) => a + e.prompt_tokens, 0);
  const read = events.reduce((a, e) => a + (e.cache_read_tokens ?? 0), 0);
  const agents = new Set(events.map((e) => e.session_id ?? "")).size;
  const failovers = events.filter((e) => e.attempts > 1).length;
  const errors = events.filter((e) => errorLabel(e)).length;
  const cells: [string, string, boolean?][] = [
    ["Messages", String(messages || "—")],
    ["Model calls", String(events.length)],
    ["Cost", usd(events.reduce((a, e) => a + e.cost_usd, 0))],
    ["Tokens", tok(events.reduce((a, e) => a + e.prompt_tokens + e.completion_tokens, 0))],
    ["Read from cache", input ? `${Math.round((read / input) * 100)}%` : "—"],
    [failovers ? "Failovers · errors" : "Agents · errors", `${failovers || agents} · ${errors}`, errors > 0],
  ];
  return (
    <div className="mb-4 grid grid-cols-3 overflow-hidden rounded-xl border border-border bg-card md:grid-cols-6">
      {cells.map(([k, v, bad]) => (
        <div key={k} className="border-b border-r border-border px-3 py-2.5 last:border-r-0 md:border-b-0">
          <div className="text-xs text-muted-foreground">{k}</div>
          <div className={cn("text-lg font-medium tabular-nums tracking-tight", bad && "text-destructive")}>{v}</div>
        </div>
      ))}
    </div>
  );
}

function Calls({ events }: { events: UsageEvent[] }) {
  return (
    <section className="mt-4 overflow-hidden rounded-xl border border-border bg-card">
      <header className="flex flex-wrap items-baseline gap-x-3 border-b border-border px-4 py-3">
        <h3 className="text-sm font-semibold">Every model call</h3>
        <p className="text-xs text-muted-foreground">{events.length} call{events.length !== 1 ? "s" : ""}, oldest first; a click on a time opens the message's trace</p>
      </header>
      <Paged rows={events}>{(pageRows) => (
      <TableScroll maxHeight="70vh" surface={false}>
        <table className="w-full text-sm">
          <thead className="sticky top-0 z-10 bg-card/95 text-left text-xs text-muted-foreground backdrop-blur">
            <tr className="border-b border-border">
              <th className="px-3 py-2 font-normal">Time</th>
              <th className="px-3 py-2 font-normal">Role</th>
              <th className="px-3 py-2 font-normal">Model</th>
              <th className="px-3 py-2 font-normal">Served by</th>
              <th className="px-3 py-2 text-right font-normal">In</th>
              <th className="px-3 py-2 text-right font-normal">Cached</th>
              <th className="px-3 py-2 text-right font-normal">Out</th>
              <th className="px-3 py-2 text-right font-normal">Cost</th>
              <th className="px-3 py-2 text-right font-normal">Latency</th>
              <th className="px-3 py-2 font-normal" />
            </tr>
          </thead>
          <tbody>
            {pageRows.map((e) => {
              const when = e.ts ? new Date(e.ts).toLocaleTimeString(undefined, { hour: "2-digit", minute: "2-digit", second: "2-digit" }) : "—";
              return (
                <tr key={e.id} className="border-b border-border/60 hover:bg-muted/40">
                  <td className="whitespace-nowrap px-3 py-2 tabular-nums text-muted-foreground">
                    {e.trace_id ? <Link to={`/traces/${e.trace_id}`} className="hover:text-foreground hover:underline" title={e.ts ?? undefined}>{when}</Link> : <span title={e.ts ?? undefined}>{when}</span>}
                  </td>
                  <td className="px-3 py-2">{roleName(e.agent_role)}</td>
                  <td className="px-3 py-2 font-mono text-xs">{e.model ? e.model.slice(e.model.lastIndexOf("/") + 1) : "—"}</td>
                  <td className="px-3 py-2 text-muted-foreground">{e.served_by || "—"}</td>
                  <td className="px-3 py-2 text-right tabular-nums">{tok(e.prompt_tokens)}</td>
                  <td className="px-3 py-2 text-right tabular-nums text-muted-foreground">{e.prompt_tokens ? `${Math.round(((e.cache_read_tokens ?? 0) / e.prompt_tokens) * 100)}%` : "—"}</td>
                  <td className="px-3 py-2 text-right tabular-nums">{tok(e.completion_tokens)}</td>
                  <td className="px-3 py-2 text-right tabular-nums">{usd(e.cost_usd)}</td>
                  <td className="px-3 py-2 text-right tabular-nums text-muted-foreground">{e.latency_ms != null ? dur(e.latency_ms) : "—"}</td>
                  <td className="px-3 py-2"><FlagsCell e={e} /></td>
                </tr>
              );
            })}
          </tbody>
        </table>
      </TableScroll>
      )}</Paged>
    </section>
  );
}

const ROLE_NAMES: Record<string, string> = { worker: "Answer", coordinator: "Coordinator", specialist: "Sub-agent", compaction: "Summary", session_title: "Session title" };
function roleName(r?: string | null): string {
  return ROLE_NAMES[r || "worker"] ?? (r || "Answer");
}


function FlagsCell({ e }: { e: UsageEvent }) {
  const items: React.ReactNode[] = [];
  if (e.cache_hit)
    items.push(
      <Badge key="ch" variant="default" className="font-mono text-[10px]">
        <Database className="mr-1 h-2.5 w-2.5" /> hit
      </Badge>,
    );
  if (e.attempts > 1)
    items.push(
      <Badge key="fo" variant="secondary" className="font-mono text-[10px]">
        <Network className="mr-1 h-2.5 w-2.5" /> {e.attempts}× failover
      </Badge>,
    );
  if (e.usage_source === "estimate") items.push(<EstimatedBadge key="est" />);
  if (e.usage_source === "counted") items.push(<CountedBadge key="counted" />);
  if (e.truncated_dropped > 0)
    items.push(
      <Badge key="tr" variant="secondary" className="font-mono text-[10px]">
        <Scissors className="mr-1 h-2.5 w-2.5" /> trim {e.truncated_dropped}
      </Badge>,
    );
  const err = errorLabel(e);
  if (err)
    items.push(
      <Badge
        key="er"
        variant="destructive"
        className="font-mono text-[10px]"
        title={err.detail || undefined}
      >
        <AlertTriangle className="mr-1 h-2.5 w-2.5" /> {err.label}
      </Badge>,
    );
  return <div className="flex flex-wrap gap-1">{items}</div>;
}


function Loading() {
  return (
    <div className="space-y-2">
      {Array.from({ length: 8 }).map((_, i) => (
        <div key={i} className="h-8 animate-pulse rounded bg-muted/40" />
      ))}
    </div>
  );
}

function ErrorBox({ msg }: { msg: string }) {
  return (
    <div className="rounded-md border border-destructive/40 bg-destructive/10 p-4 font-mono text-xs text-destructive">
      {msg}
    </div>
  );
}

function EmptyState() {
  return (
    <div className="rounded-md border border-border/30 bg-card/20 p-6 text-center font-mono text-xs text-muted-foreground">
      No events recorded for this session.
    </div>
  );
}
