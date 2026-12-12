import { useNavigate, useParams, Link } from "react-router-dom";
import {
  ArrowLeft, Activity, Database, Network, Scissors, AlertTriangle, Bot,
} from "lucide-react";
import { PageContainer, SectionHeader } from "@/components/admin/Primitives";
import { Button } from "@/components/ui/button";
import { Badge } from "@/components/ui/badge";
import { TableScroll } from "@/components/ui/table-scroll";
import { useUsageSession, errorLabel, type UsageEvent } from "@/lib/api/usage";
import { Paged } from "@/components/admin/Paged";
import { SessionAnalysis } from "@/components/traces/SessionAnalysis";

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

  return (
    <PageContainer>
      <div className="mb-4">
        <Button variant="ghost" size="sm" onClick={() => nav(-1)}>
          <ArrowLeft className="mr-1 h-4 w-4" /> back
        </Button>
      </div>

      <SectionHeader
        title={sessionId}
        description="Calls of one session."
      />

      {q.isLoading ? (
        <Loading />
      ) : q.error ? (
        <ErrorBox msg="Failed to load session details" />
      ) : !q.data?.events?.length ? (
        <EmptyState />
      ) : (
        <>
          <SummaryCards summary={q.data.summary} />
          {q.data.analysis && <SessionAnalysis analysis={q.data.analysis} events={q.data.events} />}
          {q.data.truncated && (
            <p className="mb-3 text-sm text-amber-400">This session has more calls than the gateway returns at once; the latest ones are not shown.</p>
          )}
          <Timeline events={q.data.events} />
        </>
      )}
    </PageContainer>
  );
}


function SummaryCards({ summary }: { summary: any }) {
  return (
    <div className="mb-6 grid gap-3 sm:grid-cols-2 md:grid-cols-4 lg:grid-cols-6">
      <Stat label="requests" value={String(summary.total_requests || 0)} icon={Activity} />
      <Stat label="tokens" value={fmtBigInt(summary.total_tokens || 0)} />
      <Stat
        label="cost"
        value={`$${(summary.total_cost_usd || 0).toFixed(6)}`}
      />
      <Stat
        label="agents"
        value={String(summary.distinct_agents || 0)}
        icon={Bot}
      />
      <Stat
        label="cache hits"
        value={String(summary.cache_hits || 0)}
        icon={Database}
      />
      <Stat
        label="failovers"
        value={String(summary.failovers || 0)}
        icon={Network}
      />
    </div>
  );
}


function Timeline({ events }: { events: UsageEvent[] }) {
  return (
    <section className="rounded-lg border border-border/40 bg-card/30">
      <header className="border-b border-border/30 px-5 py-3">
        <div className="font-mono text-[10px] uppercase tracking-[0.18em] text-muted-foreground">
          timeline
        </div>
        <h3 className="text-base font-semibold tracking-tight">
          {events.length} event{events.length !== 1 ? "s" : ""}
        </h3>
      </header>
      <Paged rows={events}>{(pageRows) => (
      <TableScroll maxHeight="70vh" surface={false}>
        <table className="w-full text-xs">
          <thead className="sticky top-0 z-10 bg-card/95 backdrop-blur">
            <tr className="border-b border-border/30 text-left font-mono text-[10px] uppercase tracking-wider text-muted-foreground">
              <th className="px-3 py-2 font-normal min-w-[100px]" title="Event timestamp (local time)">ts</th>
              <th className="px-3 py-2 font-normal min-w-[120px]">app</th>
              <th className="px-3 py-2 font-normal min-w-[120px]">agent</th>
              <th className="px-3 py-2 font-normal min-w-[100px]">run</th>
              <th className="px-3 py-2 font-normal min-w-[200px]">model</th>
              <th className="px-3 py-2 font-normal min-w-[120px]" title="Provider that ultimately served this request (after failover)">served by</th>
              <th className="px-3 py-2 text-right font-normal min-w-[70px]" title="Input prompt tokens">in</th>
              <th className="px-3 py-2 text-right font-normal min-w-[70px]" title="Output completion tokens">out</th>
              <th className="px-3 py-2 text-right font-normal min-w-[80px]">cost</th>
              <th className="px-3 py-2 text-right font-normal min-w-[70px]" title="Upstream latency in milliseconds">ms</th>
              <th className="px-3 py-2 font-normal min-w-[120px]">flags</th>
            </tr>
          </thead>
          <tbody className="font-mono">
            {pageRows.map((e) => (
              <tr key={e.id} className="border-b border-border/10 hover:bg-muted/20">
                <td className="px-3 py-1.5 text-muted-foreground whitespace-nowrap">
                  {e.ts ? (
                    <span title={new Date(e.ts).toISOString()}>
                      {new Date(e.ts).toLocaleString(undefined, {
                        month: "short", day: "numeric",
                        hour: "2-digit", minute: "2-digit", second: "2-digit",
                      })}
                    </span>
                  ) : "-"}
                </td>
                <td className="px-3 py-1.5">
                  {e.app_id ? (
                    <Link
                      to={`/apps/${encodeURIComponent(e.app_id)}`}
                      className="text-primary hover:underline"
                    >
                      {e.app_id}
                    </Link>
                  ) : (
                    <span className="text-muted-foreground">-</span>
                  )}
                </td>
                <td className="px-3 py-1.5 text-muted-foreground">
                  {e.agent_id || "-"}
                </td>
                <td className="px-3 py-1.5">
                  {e.run_id ? (
                    <Link
                      to={`/runs/${encodeURIComponent(e.run_id)}`}
                      className="text-primary hover:underline"
                    >
                      {e.run_id.slice(0, 8)}...
                    </Link>
                  ) : (
                    <span className="text-muted-foreground">-</span>
                  )}
                </td>
                <td className="px-3 py-1.5">{e.model || "-"}</td>
                <td className="px-3 py-1.5">
                  {e.served_by === "cache" ? (
                    <Badge variant="default" className="font-mono text-[10px]">
                      <Database className="mr-1 h-2.5 w-2.5" /> cache
                    </Badge>
                  ) : (
                    <span>{e.served_by || "-"}</span>
                  )}
                </td>
                <td className="px-3 py-1.5 text-right">{e.prompt_tokens}</td>
                <td className="px-3 py-1.5 text-right">{e.completion_tokens}</td>
                <td className="px-3 py-1.5 text-right">${e.cost_usd.toFixed(6)}</td>
                <td className="px-3 py-1.5 text-right text-muted-foreground">
                  {e.latency_ms ?? "-"}
                </td>
                <td className="px-3 py-1.5">
                  <FlagsCell e={e} />
                </td>
              </tr>
            ))}
          </tbody>
        </table>
      </TableScroll>
      )}</Paged>
    </section>
  );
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


function Stat({
  label,
  value,
  icon: Icon,
}: {
  label: string;
  value: string;
  icon?: React.ComponentType<{ className?: string }>;
}) {
  return (
    <div className="rounded-md border border-border/30 bg-background/40 p-3">
      <div className="flex items-center gap-2">
        {Icon && <Icon className="h-3 w-3 text-muted-foreground" />}
        <span className="font-mono text-[10px] uppercase tracking-wider text-muted-foreground">
          {label}
        </span>
      </div>
      <div className="mt-1 font-mono text-lg font-semibold">{value}</div>
    </div>
  );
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

function fmtBigInt(n: number): string {
  if (n >= 1e9) return `${(n / 1e9).toFixed(1)}B`;
  if (n >= 1e6) return `${(n / 1e6).toFixed(1)}M`;
  if (n >= 1e3) return `${(n / 1e3).toFixed(1)}k`;
  return String(Math.round(n));
}
