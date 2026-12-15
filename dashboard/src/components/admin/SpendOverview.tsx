import { ReactNode, useEffect, useMemo, useState } from "react";
import { Link } from "react-router-dom";
import { Area, AreaChart, ComposedChart, Bar, BarChart, CartesianGrid, Line, ResponsiveContainer, Tooltip, XAxis, YAxis } from "recharts";
import { Paged } from "@/components/admin/Paged";
import { Pager } from "@/components/admin/Pager";
import { StatCard } from "@/components/admin/Primitives";
import { DeltaLine } from "@/components/admin/PeriodControl";
import { TabbedCard, TabCount, TabLink } from "@/components/admin/TabbedCard";
import { UserCell } from "@/components/admin/UserCell";
import { TableScroll } from "@/components/ui/table-scroll";
import { cn } from "@/lib/utils";
import { useUserDirectory } from "@/lib/api/auth";
import { useUsageByApp, useUsageRequestsAdmin, useUsageSessionsList, useUsageSummary, useUsageTimeline, useUsageTopUsers } from "@/lib/api/usage";
import { delta } from "@/lib/delta";
import { spanKey, withOngoingLast, type Period } from "@/lib/period";
import { count, tokenParts, usd } from "@/lib/spend";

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

export function SpendOverview({ period, afterStats }: { period: Period; afterStats?: ReactNode }) {
  const [cursors, setCursors] = useState<(string | undefined)[]>([undefined]);
  const [appPage, setAppPage] = useState(0);
  const span = period.span;
  const now = useUsageSummary(span);
  const before = useUsageSummary(period.previous.span, period.compare);
  const spend = useUsageTimeline("cost_usd", span);
  const spendBefore = useUsageTimeline("cost_usd", period.previous.span);
  const recent = useUsageRequestsAdmin({ limit: REQUESTS_PER_PAGE, days: span, cursor: cursors[cursors.length - 1] });
  const topUsers = useUsageTopUsers("cost_usd", span, 10);
  const apps = useUsageByApp(span, 20);
  const conversations = useUsageSessionsList(span, 200);

  const rows = useMemo(() => {
    const prev = spendBefore.data?.series ?? [];
    return withOngoingLast((spend.data?.series ?? []).map((p, i) => ({ date: p.date, current: p.value, previous: prev[i]?.value ?? 0 })), "current", period.id !== "custom");
  }, [spend.data, spendBefore.data, period.id]);
  const t = now.data?.totals;
  const b = period.compare ? before.data?.totals : undefined;
  const billed = (x?: typeof t) => (x ? (x.billed_usd ?? x.cost_usd) : undefined);
  const sample = Math.min(t?.requests ?? 0, b?.requests ?? 0);
  const directory = useUserDirectory();
  const users = (topUsers.data?.users ?? []).map((u) => {
    const known = directory.data?.get(u.user_id);
    return { ...u, label: known?.email || known?.display_name || u.user_id };
  });
  const appRows = [...(apps.data?.apps ?? [])].sort((a, b) => b.cost_usd - a.cost_usd);
  const maxApp = appRows[0]?.cost_usd ?? 0;
  const appPages = Math.max(1, Math.ceil(appRows.length / APPS_PER_PAGE));
  const shownApps = appRows.slice(appPage * APPS_PER_PAGE, (appPage + 1) * APPS_PER_PAGE);
  const key = spanKey(span);
  useEffect(() => {
    setCursors([undefined]);
    setAppPage(0);
  }, [key]);

  return (
    <section className="space-y-4">
      <div className="grid grid-cols-2 gap-3 md:grid-cols-3 xl:grid-cols-5">
        <StatCard
          label="Spend"
          value={t ? usd(billed(t)!) : "—"}
          hint={period.label}
          accent="primary"
          delta={<DeltaLine period={period} {...delta(billed(t), billed(b), { better: "neutral", format: usd })} />}
        />
        <StatCard
          label="Requests"
          value={t ? count(t.requests) : "—"}
          hint={period.label}
          delta={<DeltaLine period={period} {...delta(t?.requests, b?.requests, { better: "neutral", format: count })} />}
        />
        <StatCard
          label="Tokens"
          value={t ? count(t.tokens_total) : "—"}
          hint={(t && tokenParts(t)) ?? period.label}
          delta={<DeltaLine period={period} {...delta(t?.tokens_total, b?.tokens_total, { better: "neutral", format: count })} />}
        />
        <StatCard
          label="Active users"
          value={now.data ? now.data.active_users : "—"}
          hint={period.label}
          delta={<DeltaLine period={period} {...delta(now.data?.active_users, period.compare ? before.data?.active_users : undefined, { better: "up" })} />}
        />
        <StatCard
          label="Read from cache"
          value={t?.cache_hit_rate !== undefined ? `${Math.round(t.cache_hit_rate * 100)}%` : "—"}
          hint={t?.cache_read_tokens !== undefined ? `${count(t.cache_read_tokens)} input tokens` : period.label}
          accent={t?.cache_hit_rate === undefined ? undefined : t.cache_hit_rate >= 0.5 ? "accent" : t.cache_hit_rate > 0 ? "warning" : undefined}
          delta={<DeltaLine period={period} {...delta(t?.cache_hit_rate, b?.cache_hit_rate, { better: "up", rate: true, sample, minSample: 20, format: (v) => `${Math.round(v * 100)}%` })} />}
        />
      </div>

      {afterStats}

      <div className="surface rounded-lg p-4">
        <div className="mb-2 flex flex-wrap items-baseline justify-between gap-2">
          <div className="text-sm font-medium">Spend per day</div>
          <div className="flex items-center gap-4 font-mono text-[11px] text-muted-foreground">
            <span className="flex items-center gap-1"><span className="inline-block h-2 w-3 rounded-sm bg-primary" />{period.label}</span>
            {period.compare && <span className="flex items-center gap-1"><span className="inline-block h-0 w-3 border-t border-dashed border-muted-foreground" />{period.previousLabel}</span>}
          </div>
        </div>
        <div className="h-64">
          <ResponsiveContainer width="100%" height="100%">
            <ComposedChart data={rows} margin={{ top: 8, right: 20, bottom: 0, left: 0 }}>
              <defs>
                <linearGradient id="spendFill" x1="0" y1="0" x2="0" y2="1">
                  <stop offset="0%" stopColor="hsl(var(--primary))" stopOpacity={0.35} />
                  <stop offset="100%" stopColor="hsl(var(--primary))" stopOpacity={0.03} />
                </linearGradient>
              </defs>
              <CartesianGrid strokeDasharray="3 3" stroke="hsl(var(--border))" vertical={false} />
              <XAxis dataKey="date" tick={axisTick} tickLine={false} axisLine={false} tickFormatter={(d: string) => `${Number(d.slice(8, 10))}/${Number(d.slice(5, 7))}`} interval={rows.length <= 14 ? 0 : "equidistantPreserveStart"} minTickGap={12} tickMargin={6} />
              <YAxis tick={axisTick} tickLine={false} axisLine={false} tickFormatter={(v: number) => (v === 0 ? "$0" : usd(v))} width={56} />
              <Tooltip
                contentStyle={tooltipStyle}
                formatter={(v: number, name: string) => [usd(v), name === "current" ? "this day" : name === "partial" ? "today, so far" : `same day, ${period.previousLabel}`]}
              />
              <Area type="monotone" dataKey="current" stroke="hsl(var(--primary))" strokeWidth={1.75} fill="url(#spendFill)" />
              <Line type="monotone" dataKey="partial" stroke="hsl(var(--primary))" strokeDasharray="2 4" strokeWidth={1.75} dot={false} legendType="none" />
              {period.compare && <Line type="monotone" dataKey="previous" stroke="hsl(var(--muted-foreground))" strokeDasharray="4 4" strokeWidth={1.25} dot={false} />}
            </ComposedChart>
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
            badge: recent.data?.summary ? <TabCount value={recent.data.summary.requests.toLocaleString()} /> : undefined,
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
            label={recent.data?.summary ? `${recent.data.summary.requests.toLocaleString()} requests, ${period.label}` : undefined}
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
