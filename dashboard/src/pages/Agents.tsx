import { Activity, AlertCircle, Bot, Clock, Coins, Hash } from "lucide-react";
import { useLiveDispatch } from "@/lib/api/live";
import { PageContainer, SectionHeader, StatCard } from "@/components/admin/Primitives";
import { UserCell } from "@/components/admin/UserCell";
import {
  Table,
  TableBody,
  TableCell,
  TableHead,
  TableHeader,
  TableRow,
} from "@/components/ui/table";
import { Badge } from "@/components/ui/badge";
import {
  useAgentsRunning,
  useAgentsTopCost7d,
} from "@/lib/api/dashboard";

/**
 * Live agents view. Two panels:
 *   1. Running now - polled every 3 seconds. One row per active /
 *      queued agent_runs row, with elapsed time, turns, tokens, cost,
 *      live event count.
 *   2. Top cost 7 days - rolling leaderboard from the
 *      v_agents_top_cost_7d Postgres view.
 *
 * Both queries hit gateway endpoints that select from SQL views; no
 * client-side aggregation is performed.
 */
export default function Agents() {
  const live = useLiveDispatch();
  const running = useAgentsRunning();
  const topCost = useAgentsTopCost7d();

  // "Running now" is the count of agents that produced a gateway call in the
  // last five minutes - the actual live agents. The dispatch counters below
  // ("In flight now") only see an LLM call during the instant its HTTP request
  // is on the wire, so they read ~0 even while agents are working between calls.
  const runningRows = running.data?.rows ?? [];
  const runningCount = running.data?.count ?? 0;

  return (
    <PageContainer>
      <SectionHeader
        title="Agents"
        description="Live runs and 7-day cost."
      />

      <div className="grid grid-cols-1 sm:grid-cols-3 gap-4 mb-6">
        <StatCard
          label="Running now"
          value={String(runningCount)}
        />
        {/* Tokens and cost are billing figures: they belong to the usage
            events, settled asynchronously, not to a live dispatch counter.
            Showing them here as "live" implied a precision this view never
            had. These two are what the counters actually know. */}
        <StatCard
          label="Credentials dispatching"
          value={String(
            (live.data?.rows ?? []).filter((r) => r.inflight > 0).length,
          )}
        />
        <StatCard
          label="Blocked credentials"
          value={String(live.data?.blocked_count ?? 0)}
        />
      </div>

      {/* The agents actually running: one row per agent_id that produced a
          gateway call in the last five minutes. Polled every 3s. Coarse by
          design (five-minute window, no per-run turn cap), but it answers the
          question the dispatch counters below cannot: who is working now. */}
      <h3 className="text-sm font-semibold mb-2 mt-2 flex items-center gap-2">
        <Bot className="h-4 w-4" />
        Running now
      </h3>
      {running.isLoading && !running.data ? (
        <p className="text-sm text-muted-foreground">Loading…</p>
      ) : running.isError ? (
        <p className="text-sm text-red-500 flex items-center gap-2">
          <AlertCircle className="h-4 w-4" />
          {(running.error as Error)?.message ?? "Failed to load running agents"}
        </p>
      ) : runningRows.length === 0 ? (
        <p className="text-sm text-muted-foreground italic">
          No agents running right now.
        </p>
      ) : (
        <Table>
          <TableHeader>
            <TableRow>
              <TableHead>User</TableHead>
              <TableHead>Model</TableHead>
              <TableHead className="text-right">Elapsed</TableHead>
              <TableHead className="text-right">Calls (5m)</TableHead>
              <TableHead className="text-right">Tokens</TableHead>
              <TableHead className="text-right">Cost</TableHead>
            </TableRow>
          </TableHeader>
          <TableBody>
            {runningRows.map((r) => (
              <TableRow key={r.run_id}>
                <TableCell>
                  <UserCell user_id={r.user_id} />
                </TableCell>
                <TableCell className="font-mono text-xs">
                  {r.model ?? r.provider ?? "—"}
                </TableCell>
                <TableCell className="text-right">
                  {r.elapsed_ms != null
                    ? `${(r.elapsed_ms / 1000).toFixed(1)}s`
                    : "—"}
                </TableCell>
                <TableCell className="text-right">{r.event_count}</TableCell>
                <TableCell className="text-right">
                  {(r.total_tokens ?? 0).toLocaleString()}
                </TableCell>
                <TableCell className="text-right">
                  ${Number(r.total_cost_usd).toFixed(4)}
                </TableCell>
              </TableRow>
            ))}
          </TableBody>
        </Table>
      )}

      {/* Live, from the gateway's own counters — pushed, not polled.
          What stood here queried the last five minutes of usage events and
          stamped every row "active": a finished agent kept showing as running,
          and a one-event run displayed an elapsed time of zero. */}
      <h3 className="text-sm font-semibold mb-2 mt-8 flex items-center gap-2">
        In flight now
        <span
          className={`inline-block h-1.5 w-1.5 rounded-full ${
            live.connected ? "bg-emerald-500" : "bg-muted-foreground/40"
          }`}
          title={live.connected ? "Live" : "Reconnecting…"}
        />
        {live.data && (
          <span className="text-[10px] font-mono font-normal text-muted-foreground">
            {live.data.instance}
          </span>
        )}
      </h3>
      {live.error && !live.data ? (
        <p className="text-sm text-red-500 flex items-center gap-2">
          <AlertCircle className="h-4 w-4" />
          {live.error}
        </p>
      ) : !live.data ? (
        <p className="text-sm text-muted-foreground">Connecting…</p>
      ) : live.data.inflight === 0 ? (
        <p className="text-sm text-muted-foreground italic">
          Nothing dispatching right now.
        </p>
      ) : (
        <Table>
          <TableHeader>
            <TableRow>
              <TableHead>Credential</TableHead>
              <TableHead className="text-right">In flight</TableHead>
              <TableHead className="text-right">Dispatched</TableHead>
              <TableHead className="text-right">429s in a row</TableHead>
              <TableHead>State</TableHead>
            </TableRow>
          </TableHeader>
          <TableBody>
            {live.data.rows
              .filter((r) => r.inflight > 0 || r.blocked)
              .map((r) => (
                <TableRow key={r.cred_id}>
                  <TableCell className="font-mono text-xs">
                    {r.cred_id.slice(0, 8)}
                  </TableCell>
                  <TableCell className="text-right font-semibold">
                    {r.inflight}
                  </TableCell>
                  <TableCell className="text-right">
                    {r.total_dispatched.toLocaleString()}
                  </TableCell>
                  <TableCell className="text-right">
                    {r.consecutive_429s}
                  </TableCell>
                  <TableCell>
                    {r.blocked ? (
                      <Badge variant="destructive">
                        blocked {r.blocked_for_s}s
                      </Badge>
                    ) : (
                      <Badge variant="default">dispatching</Badge>
                    )}
                  </TableCell>
                </TableRow>
              ))}
          </TableBody>
        </Table>
      )}

      <h3 className="text-sm font-semibold mb-2 mt-8 flex items-center gap-2">
        <Clock className="h-4 w-4" />
        Top users by cost (last 7 days)
      </h3>
      {topCost.isLoading ? (
        <p className="text-sm text-muted-foreground">Loading…</p>
      ) : topCost.isError ? (
        <p className="text-sm text-red-500 flex items-center gap-2">
          <AlertCircle className="h-4 w-4" />
          {(topCost.error as Error)?.message ?? "Failed to load leaderboard"}
        </p>
      ) : (topCost.data?.count ?? 0) === 0 ? (
        <p className="text-sm text-muted-foreground italic">
          No completed runs in the last 7 days yet.
        </p>
      ) : (
        <Table>
          <TableHeader>
            <TableRow>
              <TableHead>User</TableHead>
              <TableHead className="text-right">Runs</TableHead>
              <TableHead className="text-right">Tokens (7d)</TableHead>
              <TableHead className="text-right">Cost (7d)</TableHead>
              <TableHead className="text-right">Turns (7d)</TableHead>
              <TableHead className="text-right">Avg duration</TableHead>
            </TableRow>
          </TableHeader>
          <TableBody>
            {topCost.data!.rows.map((row) => (
              <TableRow key={row.user_id}>
                <TableCell>
                  <UserCell user_id={row.user_id} />
                </TableCell>
                <TableCell className="text-right">{row.run_count}</TableCell>
                <TableCell className="text-right">
                  {row.tokens_7d.toLocaleString()}
                </TableCell>
                <TableCell className="text-right">
                  ${Number(row.cost_7d_usd).toFixed(4)}
                </TableCell>
                <TableCell className="text-right">{row.turns_7d}</TableCell>
                <TableCell className="text-right">
                  {row.avg_duration_ms != null
                    ? `${(row.avg_duration_ms / 1000).toFixed(1)}s`
                    : "—"}
                </TableCell>
              </TableRow>
            ))}
          </TableBody>
        </Table>
      )}
    </PageContainer>
  );
}
