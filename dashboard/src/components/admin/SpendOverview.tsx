import { ReactNode, useEffect, useMemo, useState } from "react";
import { Link } from "react-router-dom";
import { Area, AreaChart, Bar, BarChart, CartesianGrid, Line, ResponsiveContainer, Tooltip, XAxis, YAxis } from "recharts";
import { Paged } from "@/components/admin/Paged";
import { Pager } from "@/components/admin/Pager";
import { StatCard } from "@/components/admin/Primitives";
import { TabbedCard, TabCount, TabLink } from "@/components/admin/TabbedCard";
import { UserCell } from "@/components/admin/UserCell";
import { TableScroll } from "@/components/ui/table-scroll";
import { cn } from "@/lib/utils";
import { useUserDirectory } from "@/lib/api/auth";
import { useUsageByApp, useUsageRequestsAdmin, useUsageSessionsList, useUsageTimeline, useUsageTopUsers } from "@/lib/api/usage";
import { change, count, splitPeriods, usd } from "@/lib/spend";

const PERIODS = [7, 30, 90] as const;
const REQUESTS_PER_PAGE = 8;
const CONVERSATIONS_PER_PAGE = 8;
const APPS_PER_PAGE = 6;

const axisTick = { fontSize: 10, fontFamily: "monospace", fill: "hsl(var(--muted-foreground))" };
const tooltipStyle = {
  background: "hsl(var(--popover))",
  border: "1px solid hsl(var(--border))",
  fontFamily: "monospace",
  fontSize: 11,
};

function when(iso: string): string {
  const d = new Date(iso);
  const sameDay = d.toDateString() === new Date().toDateString();
  const time = d.toLocaleTimeString([], { hour: "2-digit", minute: "2-digit" });
  return sameDay ? time : `${d.toLocaleDateString([], { day: "numeric", month: "short" })} ${time}`;
}

export function PeriodPicker({ days, onChange }: { days: number; onChange: (days: number) => void }) {
  return (
    <div className="flex gap-1" role="group" aria-label="Period">
      {PERIODS.map((p) => (
        <button
          key={p}
          type="button"
          onClick={() => onChange(p)}
          aria-pressed={days === p}
          className={cn(
            "rounded-md border px-3 py-1 font-mono text-xs",
            days === p ? "border-primary bg-primary/10 text-primary" : "border-border text-muted-foreground hover:text-foreground",
          )}
        >
          {p} days
        </button>
      ))}
    </div>
  );
}

export function SpendOverview({ days, afterStats }: { days: number; afterStats?: ReactNode }) {
  const [cursors, setCursors] = useState<(string | undefined)[]>([undefined]);
  const [appPage, setAppPage] = useState(0);
  const spend = useUsageTimeline("cost_usd", days * 2);
  const requests = useUsageTimeline("requests", days * 2);
  const recent = useUsageRequestsAdmin({ limit: REQUESTS_PER_PAGE, days, cursor: cursors[cursors.length - 1] });
  const topUsers = useUsageTopUsers("cost_usd", days, 10);
  const apps = useUsageByApp(days, 20);
  const conversations = useUsageSessionsList(days, 200);

  const spendSplit = useMemo(() => splitPeriods(spend.data?.series ?? [], days), [spend.data, days]);
  const reqSplit = useMemo(() => splitPeriods(requests.data?.series ?? [], days), [requests.data, days]);
  const summary = recent.data?.summary;
  const cachedShare = summary && summary.prompt_tokens > 0 ? (summary.cache_read_tokens / summary.prompt_tokens) * 100 : 0;
  const directory = useUserDirectory();
  const users = (topUsers.data?.users ?? []).map((u) => {
    const known = directory.data?.get(u.user_id);
    return { ...u, label: known?.email || known?.display_name || u.user_id };
  });
  const appRows = [...(apps.data?.apps ?? [])].sort((a, b) => b.cost_usd - a.cost_usd);
  const maxApp = appRows[0]?.cost_usd ?? 0;
  const appPages = Math.max(1, Math.ceil(appRows.length / APPS_PER_PAGE));
  const shownApps = appRows.slice(appPage * APPS_PER_PAGE, (appPage + 1) * APPS_PER_PAGE);
  useEffect(() => {
    setCursors([undefined]);
    setAppPage(0);
  }, [days]);

  return (
    <section className="space-y-4">
      <div className="grid grid-cols-2 gap-3 md:grid-cols-4">
        <StatCard label={`Spend · ${days} days`} value={usd(spendSplit.current)} hint={change(spendSplit.current, spendSplit.previous)} accent="primary" />
        <StatCard label="Requests" value={count(reqSplit.current)} hint={change(reqSplit.current, reqSplit.previous)} />
        <StatCard label="Active users" value={summary ? summary.distinct_users : "—"} hint={`over ${days} days`} />
        <StatCard
          label="Read from cache"
          value={summary ? `${cachedShare.toFixed(0)}%` : "—"}
          hint={summary ? `${count(summary.cache_read_tokens)} of ${count(summary.prompt_tokens)} input tokens` : undefined}
          accent={cachedShare >= 50 ? "accent" : cachedShare > 0 ? "warning" : undefined}
        />
      </div>

      {afterStats}

      <div className="surface rounded-lg p-4">
        <div className="mb-2 flex flex-wrap items-baseline justify-between gap-2">
          <div className="text-sm font-medium">Spend per day</div>
          <div className="flex items-center gap-4 font-mono text-[11px] text-muted-foreground">
            <span className="flex items-center gap-1"><span className="inline-block h-2 w-3 rounded-sm bg-primary" />last {days} days</span>
            <span className="flex items-center gap-1"><span className="inline-block h-0 w-3 border-t border-dashed border-muted-foreground" />previous {days} days</span>
          </div>
        </div>
        <div className="h-64">
          <ResponsiveContainer width="100%" height="100%">
            <AreaChart data={spendSplit.rows}>
              <defs>
                <linearGradient id="spendFill" x1="0" y1="0" x2="0" y2="1">
                  <stop offset="0%" stopColor="hsl(var(--primary))" stopOpacity={0.35} />
                  <stop offset="100%" stopColor="hsl(var(--primary))" stopOpacity={0.03} />
                </linearGradient>
              </defs>
              <CartesianGrid strokeDasharray="3 3" stroke="hsl(var(--border))" vertical={false} />
              <XAxis dataKey="date" tick={axisTick} tickLine={false} axisLine={false} tickFormatter={(d: string) => `${Number(d.slice(8, 10))}/${Number(d.slice(5, 7))}`} minTickGap={16} />
              <YAxis tick={axisTick} tickLine={false} axisLine={false} tickFormatter={(v: number) => usd(v)} width={56} />
              <Tooltip
                contentStyle={tooltipStyle}
                formatter={(v: number, name: string) => [usd(v), name === "current" ? "this day" : `same day, previous ${days} days`]}
              />
              <Area type="monotone" dataKey="current" stroke="hsl(var(--primary))" strokeWidth={1.75} fill="url(#spendFill)" />
              <Line type="monotone" dataKey="previous" stroke="hsl(var(--muted-foreground))" strokeDasharray="4 4" strokeWidth={1.25} dot={false} />
            </AreaChart>
          </ResponsiveContainer>
        </div>
      </div>

      <div className="grid gap-4 lg:grid-cols-2">
        <div className="surface rounded-lg p-4">
          <div className="mb-2 text-sm font-medium">Top users by spend</div>
          {users.length === 0 ? (
            <p className="py-8 text-center text-sm text-muted-foreground">No spend in this period.</p>
          ) : (
            <div style={{ height: Math.max(160, users.length * 30) }}>
              <ResponsiveContainer width="100%" height="100%">
                <BarChart data={users} layout="vertical" margin={{ left: 8, right: 16 }}>
                  <XAxis type="number" tick={axisTick} tickLine={false} axisLine={false} tickFormatter={(v: number) => usd(v)} />
                  <YAxis type="category" dataKey="label" tick={axisTick} tickLine={false} axisLine={false} width={190} tickFormatter={(u: string) => (u.length > 28 ? `${u.slice(0, 27)}…` : u)} />
                  <Tooltip contentStyle={tooltipStyle} formatter={(v: number) => [usd(v), "spend"]} cursor={{ fill: "hsl(var(--muted))" }} />
                  <Bar dataKey="value" fill="hsl(var(--primary))" radius={[0, 3, 3, 0]} />
                </BarChart>
              </ResponsiveContainer>
            </div>
          )}
        </div>

        <div className="surface rounded-lg p-4">
          <div className="mb-2 text-sm font-medium">Spend by application</div>
          {appRows.length === 0 ? (
            <p className="py-8 text-center text-sm text-muted-foreground">No application has spent in this period.</p>
          ) : (
            <ul className="space-y-3">
              {shownApps.map((a) => (
                <li key={a.app_id}>
                  <div className="flex items-baseline justify-between gap-2 text-sm">
                    <span className="truncate font-mono">{a.app_id}</span>
                    <span className="font-mono tabular-nums">{usd(a.cost_usd)}</span>
                  </div>
                  <div className="mt-1 h-1.5 rounded-full bg-muted">
                    <div className="h-1.5 rounded-full bg-primary" style={{ width: `${maxApp > 0 ? (a.cost_usd / maxApp) * 100 : 0}%` }} />
                  </div>
                  <div className="mt-1 font-mono text-[11px] text-muted-foreground">
                    {count(a.requests)} requests · {a.users} users · {a.sessions} conversations
                  </div>
                </li>
              ))}
            </ul>
          )}
          {appRows.length > APPS_PER_PAGE && (
            <Pager
              page={appPage + 1}
              label={`${appRows.length} applications`}
              hasPrevious={appPage > 0}
              hasNext={appPage < appPages - 1}
              onPrevious={() => setAppPage((p) => p - 1)}
              onNext={() => setAppPage((p) => p + 1)}
            />
          )}
        </div>
      </div>

      <TabbedCard
        label="Activity"
        tabs={[
          {
            value: "conversations",
            label: "Conversations",
            badge: conversations.data ? <TabCount value={conversations.data.sessions.length} /> : undefined,
            action: <TabLink to="/sessions">All conversations →</TabLink>,
            content: (
              <Paged rows={conversations.data?.sessions ?? []} size={CONVERSATIONS_PER_PAGE}>{(pageRows) => (
          <TableScroll surface={false}>
            <table className="w-full text-sm">
              <thead>
                <tr className="text-left font-mono text-[10px] uppercase tracking-wider text-muted-foreground">
                  <th className="py-2 pr-3">Last activity</th>
                  <th className="py-2 pr-3">User</th>
                  <th className="py-2 pr-3">App</th>
                  <th className="py-2 pr-3 text-right">Requests</th>
                  <th className="py-2 pr-3 text-right">Tokens</th>
                  <th className="py-2 pr-3 text-right">Cost</th>
                  <th className="py-2" />
                </tr>
              </thead>
              <tbody>
                {pageRows.map((c) => (
                  <tr key={c.session_id} className="border-t border-border">
                    <td className="py-2 pr-3 font-mono text-xs text-muted-foreground">{c.last_seen_at ? when(c.last_seen_at) : "—"}</td>
                    <td className="py-2 pr-3">{c.user_id ? <Link to={`/users/${encodeURIComponent(c.user_id)}`}><UserCell user_id={c.user_id} /></Link> : "—"}</td>
                    <td className="py-2 pr-3 font-mono text-xs">{c.app_id ?? "—"}</td>
                    <td className="py-2 pr-3 text-right font-mono tabular-nums">{c.events}</td>
                    <td className="py-2 pr-3 text-right font-mono tabular-nums">{count(c.prompt_tokens + c.completion_tokens)}</td>
                    <td className="py-2 pr-3 text-right font-mono tabular-nums">{usd(c.cost_usd)}</td>
                    <td className="py-2 text-right"><Link to={`/sessions/${encodeURIComponent(c.session_id)}`} className="font-mono text-[11px] text-primary hover:underline">open →</Link></td>
                  </tr>
                ))}
                {conversations.data && conversations.data.sessions.length === 0 && (
                  <tr>
                    <td colSpan={7} className="py-8 text-center text-muted-foreground">No conversation in this period.</td>
                  </tr>
                )}
              </tbody>
            </table>
          </TableScroll>
        )}</Paged>
            ),
          },
          {
            value: "requests",
            label: "Requests",
            badge: summary ? <TabCount value={summary.requests.toLocaleString()} /> : undefined,
            action: <TabLink to="/usage">All requests →</TabLink>,
            content: (
              <>
              <TableScroll surface={false}>
          <table className="w-full text-sm">
            <thead>
              <tr className="text-left font-mono text-[10px] uppercase tracking-wider text-muted-foreground">
                <th className="py-2 pr-3">When</th>
                <th className="py-2 pr-3">User</th>
                <th className="py-2 pr-3">App</th>
                <th className="py-2 pr-3">Conversation</th>
                <th className="py-2 pr-3 text-right">Tokens in · cached · out</th>
                <th className="py-2 text-right">Cost</th>
              </tr>
            </thead>
            <tbody>
              {(recent.data?.items ?? []).map((r) => (
                <tr key={r.id} className="border-t border-border">
                  <td className="py-2 pr-3 font-mono text-xs text-muted-foreground">{when(r.created_at)}</td>
                  <td className="py-2 pr-3"><Link to={`/users/${encodeURIComponent(r.user_id)}`}><UserCell user_id={r.user_id} /></Link></td>
                  <td className="py-2 pr-3 font-mono text-xs">{r.app_id ?? "—"}</td>
                  <td className="py-2 pr-3 font-mono text-xs">
                    {r.session_id ? <Link to={`/sessions/${encodeURIComponent(r.session_id)}`} className="text-primary hover:underline">{r.session_id.slice(0, 8)}</Link> : "—"}
                  </td>
                  <td className="py-2 pr-3 text-right font-mono text-xs tabular-nums">
                    {count(r.prompt_tokens)} · <span className={r.cache_read_tokens > 0 ? "text-accent" : "text-muted-foreground"}>{count(r.cache_read_tokens)}</span> · {count(r.completion_tokens)}
                  </td>
                  <td className={cn("py-2 text-right font-mono tabular-nums", r.error_code ? "text-destructive" : "")}>{r.error_code ? r.error_code : usd(r.cost_usd)}</td>
                </tr>
              ))}
              {recent.data && recent.data.items.length === 0 && (
                <tr>
                  <td colSpan={6} className="py-8 text-center text-muted-foreground">No request in this period.</td>
                </tr>
              )}
            </tbody>
          </table>
        </TableScroll>
        {recent.data && (
          <Pager
            page={cursors.length}
            label={summary ? `${summary.requests.toLocaleString()} requests in ${days} days` : undefined}
            hasPrevious={cursors.length > 1}
            hasNext={recent.data.has_more}
            loading={recent.isFetching}
            onPrevious={() => setCursors((c) => c.slice(0, -1))}
            onNext={() => recent.data?.next_cursor && setCursors((c) => [...c, recent.data!.next_cursor])}
          />
        )}
              </>
            ),
          },
        ]}
      />
    </section>
  );
}
