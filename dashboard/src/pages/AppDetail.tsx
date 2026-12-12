import { useMemo, useState } from "react";
import { Link, useNavigate, useParams, useSearchParams } from "react-router-dom";
import { ArrowLeft, Activity, Users as UsersIcon, Bot, Layers3 } from "lucide-react";
import { PageContainer, SectionHeader } from "@/components/admin/Primitives";
import { UserCell } from "@/components/admin/UserCell";
import { Button } from "@/components/ui/button";
import { Badge } from "@/components/ui/badge";
import { TableScroll } from "@/components/ui/table-scroll";
import {
  Select,
  SelectContent,
  SelectItem,
  SelectTrigger,
  SelectValue,
} from "@/components/ui/select";
import {
  useUsageByApp,
  useUsageAppUsers,
  useUsageAppAgents,
  useUsageConversations,
  type UsageAppRow,
  type UsageAppUserRow,
  type UsageAppAgentRow,
} from "@/lib/api/usage";
import { MessagesSquare } from "lucide-react";
import { Paged } from "@/components/admin/Paged";

/**
 * App detail page. Shows for one app_id:
 *   - aggregate stats (requests, tokens, cost, distinct users/agents/sessions)
 *   - top users (sorted by cost) - clickable -> /users/{id}
 *   - top agents (sorted by cost) - includes sub-agents
 *
 * Optional ?user_id=X filter: scopes the agents view to one user (use case:
 * "show me what MY agents on app X cost").
 */
export default function AppDetail() {
  const { appId = "" } = useParams<{ appId: string }>();
  const nav = useNavigate();
  const [search] = useSearchParams();
  const filterUserId = search.get("user_id") || undefined;
  const [days, setDays] = useState<number>(30);

  // We reuse useUsageByApp WITHOUT user_id to get the headline stats
  // for this app. The endpoint returns ALL apps; we filter to ours.
  const allApps = useUsageByApp(days, 200, filterUserId);
  const thisApp = useMemo<UsageAppRow | undefined>(
    () => allApps.data?.apps.find((a) => a.app_id === appId),
    [allApps.data, appId],
  );

  const usersQ = useUsageAppUsers(appId, days, 50);
  const agentsQ = useUsageAppAgents(appId, days, 50, filterUserId);

  return (
    <PageContainer>
      <div className="mb-4">
        <Button variant="ghost" size="sm" onClick={() => nav(-1)}>
          <ArrowLeft className="mr-1 h-4 w-4" /> back
        </Button>
      </div>

      <SectionHeader
        title={appId}
        description={
          filterUserId
            ? `Scoped to user ${filterUserId.slice(0, 12)}...`
            : "All users."
        }
        action={
          <Select value={String(days)} onValueChange={(v) => setDays(Number(v))}>
            <SelectTrigger className="h-8 w-32 font-mono text-xs">
              <SelectValue />
            </SelectTrigger>
            <SelectContent>
              <SelectItem value="1">1 day</SelectItem>
              <SelectItem value="7">7 days</SelectItem>
              <SelectItem value="30">30 days</SelectItem>
              <SelectItem value="90">90 days</SelectItem>
            </SelectContent>
          </Select>
        }
      />

      {/* Headline stats */}
      <div className="mb-6 grid gap-3 sm:grid-cols-2 md:grid-cols-4">
        <StatCard
          label="requests"
          value={thisApp?.requests.toLocaleString() ?? "-"}
          hint={
            thisApp?.avg_latency_ms
              ? `avg ${thisApp.avg_latency_ms}ms`
              : undefined
          }
          icon={Activity}
        />
        <StatCard
          label="tokens"
          value={fmtBigInt(thisApp?.tokens_total ?? 0)}
          hint={
            thisApp
              ? `${fmtBigInt(thisApp.tokens_input)} in / ${fmtBigInt(thisApp.tokens_output)} out`
              : undefined
          }
          icon={Layers3}
        />
        <StatCard
          label="cost"
          value={`$${(thisApp?.cost_usd ?? 0).toFixed(6)}`}
          icon={Activity}
        />
        <StatCard
          label="distinct users / agents / sessions"
          value={
            thisApp
              ? `${thisApp.users} / ${thisApp.agents} / ${thisApp.sessions}`
              : "-"
          }
          icon={UsersIcon}
        />
      </div>

      <ConversationDepthSection appId={appId} userId={filterUserId} days={days} />

      <div className="grid gap-6 lg:grid-cols-2">
        {/* Top users */}
        <section className="rounded-lg border border-border/40 bg-card/30 p-5">
          <header className="mb-4">
            <div className="font-mono text-[10px] uppercase tracking-[0.18em] text-muted-foreground">
              attribution
            </div>
            <h3 className="text-lg font-semibold tracking-tight">Top users</h3>
            <p className="mt-1 text-xs text-muted-foreground">
              Who consumes this app's budget. Click to drill down.
            </p>
          </header>
          {usersQ.isLoading ? (
            <SkeletonRows />
          ) : usersQ.data?.users?.length ? (
            <UsersTable rows={usersQ.data.users} />
          ) : (
            <Empty>No user activity in the last {days} day{days !== 1 ? "s" : ""}.</Empty>
          )}
        </section>

        {/* Top agents */}
        <section className="rounded-lg border border-border/40 bg-card/30 p-5">
          <header className="mb-4">
            <div className="font-mono text-[10px] uppercase tracking-[0.18em] text-muted-foreground">
              attribution
            </div>
            <h3 className="text-lg font-semibold tracking-tight">
              Top agents {filterUserId ? "(this user only)" : "(all users)"}
            </h3>
            <p className="mt-1 text-xs text-muted-foreground">
              Includes sub-agents. Sorted by cost.
            </p>
          </header>
          {agentsQ.isLoading ? (
            <SkeletonRows />
          ) : agentsQ.data?.agents?.length ? (
            <AgentsTable rows={agentsQ.data.agents} />
          ) : (
            <Empty>No agent activity in the last {days} day{days !== 1 ? "s" : ""}.</Empty>
          )}
        </section>
      </div>
    </PageContainer>
  );
}


// ── Subcomponents ───────────────────────────────────────────────────


function StatCard({
  label,
  value,
  hint,
  icon: Icon,
}: {
  label: string;
  value: string;
  hint?: string;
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
      <div className="mt-1 font-mono text-xl font-semibold">{value}</div>
      {hint && <div className="mt-0.5 font-mono text-[10px] text-muted-foreground">{hint}</div>}
    </div>
  );
}

function UsersTable({ rows }: { rows: UsageAppUserRow[] }) {
  return (
    <Paged rows={rows}>{(pageRows) => (
    <TableScroll surface={false}>
      <table className="w-full text-sm">
        <thead>
          <tr className="border-b border-border/30 text-left font-mono text-[10px] uppercase tracking-wider text-muted-foreground">
            <th className="pb-2 font-normal">user</th>
            <th className="pb-2 text-right font-normal">requests</th>
            <th className="pb-2 text-right font-normal">tokens</th>
            <th className="pb-2 text-right font-normal">cost</th>
            <th className="pb-2 text-right font-normal">sessions</th>
          </tr>
        </thead>
        <tbody className="font-mono text-xs">
          {pageRows.map((u) => (
            <tr key={u.user_id} className="border-b border-border/10 hover:bg-muted/20">
              <td className="py-2">
                <UserCell user_id={u.user_id} />
              </td>
              <td className="py-2 text-right">{u.requests.toLocaleString()}</td>
              <td className="py-2 text-right">{fmtBigInt(u.tokens_total)}</td>
              <td className="py-2 text-right">${u.cost_usd.toFixed(6)}</td>
              <td className="py-2 text-right">{u.sessions}</td>
            </tr>
          ))}
        </tbody>
      </table>
    </TableScroll>
    )}</Paged>
  );
}

function AgentsTable({ rows }: { rows: UsageAppAgentRow[] }) {
  return (
    <Paged rows={rows}>{(pageRows) => (
    <TableScroll surface={false}>
      <table className="w-full text-sm">
        <thead>
          <tr className="border-b border-border/30 text-left font-mono text-[10px] uppercase tracking-wider text-muted-foreground">
            <th className="pb-2 font-normal">agent</th>
            <th className="pb-2 text-right font-normal">requests</th>
            <th className="pb-2 text-right font-normal">tokens</th>
            <th className="pb-2 text-right font-normal">cost</th>
            <th className="pb-2 text-right font-normal">avg ms</th>
          </tr>
        </thead>
        <tbody className="font-mono text-xs">
          {pageRows.map((a) => (
            <tr key={a.agent_id} className="border-b border-border/10 hover:bg-muted/20">
              <td className="py-2">
                <span className="inline-flex items-center gap-1">
                  <Bot className="h-3 w-3 text-muted-foreground" />
                  {a.agent_id}
                </span>
              </td>
              <td className="py-2 text-right">{a.requests.toLocaleString()}</td>
              <td className="py-2 text-right">{fmtBigInt(a.tokens_total)}</td>
              <td className="py-2 text-right">${a.cost_usd.toFixed(6)}</td>
              <td className="py-2 text-right text-muted-foreground">
                {a.avg_latency_ms ?? "-"}
              </td>
            </tr>
          ))}
        </tbody>
      </table>
    </TableScroll>
    )}</Paged>
  );
}

function SkeletonRows() {
  return (
    <div className="space-y-2">
      {Array.from({ length: 5 }).map((_, i) => (
        <div key={i} className="h-6 animate-pulse rounded bg-muted/40" />
      ))}
    </div>
  );
}

function Empty({ children }: { children: React.ReactNode }) {
  return (
    <div className="font-mono text-xs text-muted-foreground">{children}</div>
  );
}

function fmtBigInt(n: number): string {
  if (n >= 1e9) return `${(n / 1e9).toFixed(1)}B`;
  if (n >= 1e6) return `${(n / 1e6).toFixed(1)}M`;
  if (n >= 1e3) return `${(n / 1e3).toFixed(1)}k`;
  return String(Math.round(n));
}


// ── Conversation depth section ──────────────────────────────────────


function ConversationDepthSection({
  appId,
  userId,
  days,
}: {
  appId: string;
  userId?: string;
  days: number;
}) {
  const q = useUsageConversations(days, appId, userId);

  return (
    <section className="mb-6 rounded-lg border border-border/40 bg-card/30 p-5">
      <header className="mb-4">
        <div className="font-mono text-[10px] uppercase tracking-[0.18em] text-muted-foreground">
          conversation depth
        </div>
        <h3 className="text-lg font-semibold tracking-tight">
          <MessagesSquare className="mr-1 inline h-4 w-4" />
          Session conversation metrics
        </h3>
        <p className="mt-1 text-xs text-muted-foreground">
          Events per session distribution. Helps spot loops (very high max),
          shallow apps (avg = 1), or healthy conversations.
        </p>
      </header>

      {q.isLoading ? (
        <div className="font-mono text-xs text-muted-foreground">Loading...</div>
      ) : q.error ? (
        <div className="font-mono text-xs text-destructive">Failed</div>
      ) : q.data && q.data.total_sessions > 0 ? (
        <div className="grid grid-cols-2 gap-3 sm:grid-cols-3 md:grid-cols-6">
          <DepthStat label="sessions" value={q.data.total_sessions.toLocaleString()} />
          <DepthStat
            label="single-event"
            value={`${q.data.single_event_sessions} (${((q.data.single_event_sessions / q.data.total_sessions) * 100).toFixed(0)}%)`}
          />
          <DepthStat label="avg events" value={q.data.avg_events_per_session.toFixed(2)} />
          <DepthStat label="median" value={String(q.data.median_events_per_session)} />
          <DepthStat label="p95" value={String(q.data.p95_events_per_session)} />
          <DepthStat
            label="max"
            value={String(q.data.max_events_per_session)}
            warn={q.data.max_events_per_session > 50}
          />
        </div>
      ) : (
        <div className="font-mono text-xs text-muted-foreground">
          No conversation data in the last {days} day{days !== 1 ? "s" : ""}.
        </div>
      )}
    </section>
  );
}


function DepthStat({
  label,
  value,
  warn,
}: {
  label: string;
  value: string;
  warn?: boolean;
}) {
  return (
    <div className="rounded-md border border-border/30 bg-background/40 p-3">
      <div className="font-mono text-[10px] uppercase tracking-wider text-muted-foreground">
        {label}
      </div>
      <div
        className={`mt-1 font-mono text-base font-semibold ${warn ? "text-amber-500" : ""}`}
      >
        {value}
      </div>
    </div>
  );
}
