import { useState } from "react";
import { Link } from "react-router-dom";
import {
  Layers3, MessagesSquare, TrendingUp, Database, Network, AlertTriangle,
} from "lucide-react";
import { PageContainer, SectionHeader } from "@/components/admin/Primitives";
import { Badge } from "@/components/ui/badge";
import { TableScroll } from "@/components/ui/table-scroll";
import {
  Select, SelectContent, SelectItem, SelectTrigger, SelectValue,
} from "@/components/ui/select";
import {
  Area, AreaChart, ResponsiveContainer, Tooltip, XAxis, YAxis,
} from "recharts";
import {
  useMyUsageApps, useMyUsageForecast, useMyUsageSessions,
} from "@/lib/api/usage";
import { Paged } from "@/components/admin/Paged";

/**
 * Personal dashboard for the JWT user. No admin role required - the
 * /v1/usage/me/* endpoints scope queries to the principal automatically.
 */
export default function MyUsage() {
  const [days, setDays] = useState<number>(30);
  const apps = useMyUsageApps(days, 50);
  const forecast = useMyUsageForecast(7);
  const sessions = useMyUsageSessions(days, 30);

  return (
    <PageContainer>
      <SectionHeader
        title="My usage"
        description="Your apps, sessions and month forecast."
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

      {/* Forecast */}
      <section className="mb-6 rounded-lg border border-border/40 bg-card/30 p-5">
        <header className="mb-4">
          <div className="font-mono text-[10px] uppercase tracking-[0.18em] text-muted-foreground">
            forecast
          </div>
          <h3 className="text-lg font-semibold tracking-tight">
            <TrendingUp className="mr-1 inline h-4 w-4" />
            Cost projection
          </h3>
        </header>
        {forecast.isLoading ? (
          <div className="font-mono text-xs text-muted-foreground">Loading...</div>
        ) : forecast.data ? (
          <>
            <div className="grid grid-cols-2 gap-3 sm:grid-cols-4">
              <Card label="daily avg" value={`$${forecast.data.daily_avg_cost_usd.toFixed(6)}`} />
              <Card label="month-to-date" value={`$${forecast.data.month_to_date_cost_usd.toFixed(6)}`} />
              <Card label="projected EOM" value={`$${forecast.data.projected_eom_cost_usd.toFixed(6)}`} highlight />
              <Card label="days left" value={String(forecast.data.days_remaining_in_month)} />
            </div>
            {forecast.data.series.length > 0 && (
              <div className="mt-4 h-40">
                <ResponsiveContainer width="100%" height="100%">
                  <AreaChart data={forecast.data.series}>
                    <defs>
                      <linearGradient id="myCost" x1="0" y1="0" x2="0" y2="1">
                        <stop offset="5%" stopColor="hsl(var(--primary))" stopOpacity={0.4} />
                        <stop offset="95%" stopColor="hsl(var(--primary))" stopOpacity={0} />
                      </linearGradient>
                    </defs>
                    <XAxis
                      dataKey="day"
                      tick={{ fontSize: 9, fontFamily: "monospace", fill: "hsl(var(--muted-foreground))" }}
                      tickFormatter={(v: string) => v.slice(5)}
                    />
                    <YAxis
                      tick={{ fontSize: 9, fontFamily: "monospace", fill: "hsl(var(--muted-foreground))" }}
                      tickFormatter={(v: number) => `$${v.toFixed(4)}`}
                    />
                    <Tooltip
                      formatter={(v: number) => [`$${v.toFixed(6)}`, "cost"]}
                      contentStyle={{ backgroundColor: "hsl(var(--popover))", border: "1px solid hsl(var(--border))", fontSize: 11, fontFamily: "monospace" }}
                    />
                    <Area type="monotone" dataKey="cost_usd" stroke="hsl(var(--primary))" fill="url(#myCost)" strokeWidth={2} />
                  </AreaChart>
                </ResponsiveContainer>
              </div>
            )}
          </>
        ) : (
          <div className="font-mono text-xs text-muted-foreground">No data</div>
        )}
      </section>

      {/* Apps consumed */}
      <section className="mb-6 rounded-lg border border-border/40 bg-card/30 p-5">
        <header className="mb-4">
          <div className="font-mono text-[10px] uppercase tracking-[0.18em] text-muted-foreground">
            apps
          </div>
          <h3 className="text-lg font-semibold tracking-tight">
            <Layers3 className="mr-1 inline h-4 w-4" />
            Apps you've consumed
          </h3>
        </header>
        {apps.isLoading ? (
          <div className="font-mono text-xs text-muted-foreground">Loading...</div>
        ) : apps.data?.apps?.length ? (
          <Paged rows={apps.data.apps}>{(pageRows) => (
          <TableScroll surface={false}>
            <table className="w-full text-base">
              <thead>
                <tr className="border-b border-border/30 text-left font-mono text-xs uppercase tracking-wider text-muted-foreground">
                  <th className="pb-2 font-normal">app</th>
                  <th className="pb-2 text-right font-normal">requests</th>
                  <th className="pb-2 text-right font-normal">tokens</th>
                  <th className="pb-2 text-right font-normal">cost</th>
                  <th className="pb-2 text-right font-normal">sessions</th>
                  <th className="pb-2 text-right font-normal">agents</th>
                </tr>
              </thead>
              <tbody className="font-mono text-sm">
                {pageRows.map((a) => (
                  <tr key={a.app_id} className="border-b border-border/10 hover:bg-muted/20">
                    <td className="py-2">
                      <Link to={`/apps/${encodeURIComponent(a.app_id)}`} className="text-primary hover:underline">
                        {a.app_id}
                      </Link>
                    </td>
                    <td className="py-2 text-right">{a.requests.toLocaleString()}</td>
                    <td className="py-2 text-right">{fmtBigInt(a.tokens_total)}</td>
                    <td className="py-2 text-right">${a.cost_usd.toFixed(6)}</td>
                    <td className="py-2 text-right">{a.sessions}</td>
                    <td className="py-2 text-right">{a.agents}</td>
                  </tr>
                ))}
              </tbody>
            </table>
          </TableScroll>
          )}</Paged>
        ) : (
          <div className="font-mono text-xs text-muted-foreground">
            You haven't used any apps in the last {days} day{days !== 1 ? "s" : ""}.
          </div>
        )}
      </section>

      {/* Recent sessions */}
      <section className="rounded-lg border border-border/40 bg-card/30 p-5">
        <header className="mb-4">
          <div className="font-mono text-[10px] uppercase tracking-[0.18em] text-muted-foreground">
            sessions
          </div>
          <h3 className="text-lg font-semibold tracking-tight">
            <MessagesSquare className="mr-1 inline h-4 w-4" />
            Your recent sessions
          </h3>
        </header>
        {sessions.isLoading ? (
          <div className="font-mono text-xs text-muted-foreground">Loading...</div>
        ) : sessions.data?.sessions?.length ? (
          <Paged rows={sessions.data.sessions}>{(pageRows) => (
          <TableScroll surface={false}>
            <table className="w-full text-base">
              <thead>
                <tr className="border-b border-border/30 text-left font-mono text-xs uppercase tracking-wider text-muted-foreground">
                  <th className="pb-2 font-normal">session</th>
                  <th className="pb-2 font-normal">app</th>
                  <th className="pb-2 text-right font-normal">events</th>
                  <th className="pb-2 text-right font-normal">tokens</th>
                  <th className="pb-2 text-right font-normal">cost</th>
                  <th className="pb-2 text-right font-normal">last seen</th>
                </tr>
              </thead>
              <tbody className="font-mono text-sm">
                {pageRows.map((s) => (
                  <tr key={s.session_id} className="border-b border-border/10 hover:bg-muted/20">
                    <td className="py-2">
                      <Link to={`/sessions/${encodeURIComponent(s.session_id)}`} className="text-primary hover:underline">
                        {s.session_id.length > 18 ? s.session_id.slice(0, 18) + "..." : s.session_id}
                      </Link>
                    </td>
                    <td className="py-2">
                      {s.app_id ? (
                        <Link to={`/apps/${encodeURIComponent(s.app_id)}`} className="text-primary hover:underline">
                          {s.app_id}
                        </Link>
                      ) : <span className="text-muted-foreground">-</span>}
                    </td>
                    <td className="py-2 text-right">{s.events}</td>
                    <td className="py-2 text-right">{fmtBigInt(s.prompt_tokens + s.completion_tokens)}</td>
                    <td className="py-2 text-right">${s.cost_usd.toFixed(6)}</td>
                    <td className="py-2 text-right text-muted-foreground">
                      {s.last_seen_at ? new Date(s.last_seen_at).toLocaleString() : "-"}
                    </td>
                  </tr>
                ))}
              </tbody>
            </table>
          </TableScroll>
          )}</Paged>
        ) : (
          <div className="font-mono text-xs text-muted-foreground">
            No sessions in the last {days} day{days !== 1 ? "s" : ""}.
          </div>
        )}
      </section>
    </PageContainer>
  );
}


function Card({ label, value, highlight }: { label: string; value: string; highlight?: boolean }) {
  return (
    <div className="rounded-md border border-border/30 bg-background/40 p-3">
      <div className="font-mono text-[10px] uppercase tracking-wider text-muted-foreground">{label}</div>
      <div className={`mt-1 font-mono text-lg font-semibold ${highlight ? "text-primary" : ""}`}>{value}</div>
    </div>
  );
}

function fmtBigInt(n: number): string {
  if (n >= 1e9) return `${(n / 1e9).toFixed(1)}B`;
  if (n >= 1e6) return `${(n / 1e6).toFixed(1)}M`;
  if (n >= 1e3) return `${(n / 1e3).toFixed(1)}k`;
  return String(Math.round(n));
}
