import { Fragment, useState } from "react";
import {
  Area,
  AreaChart,
  Bar,
  BarChart,
  CartesianGrid,
  ResponsiveContainer,
  Tooltip,
  XAxis,
  YAxis,
} from "recharts";
import { Activity, AlertTriangle, Boxes, Database, Layers3, Network, Scissors, Server, Timer, Users as UsersIcon, Zap } from "lucide-react";
import { PageContainer, SectionHeader, StatCard } from "@/components/admin/Primitives";
import { ExportButton } from "@/components/admin/ExportButton";
import { SearchPicker } from "@/components/admin/SearchPicker";
import {
  Select,
  SelectContent,
  SelectItem,
  SelectTrigger,
  SelectValue,
} from "@/components/ui/select";
import { Link } from "react-router-dom";
import { cn } from "@/lib/utils";
import { Badge } from "@/components/ui/badge";
import { Button } from "@/components/ui/button";
import { Input } from "@/components/ui/input";
import { TableScroll } from "@/components/ui/table-scroll";
import {
  useUsageByApp,
  useUsageByMonth,
  useUsageCacheStats,
  useUsageErrorBreakdown,
  useUsageFailoverStats,
  useUsageHourlyHeatmap,
  useUsageLatencyStats,
  useUsageRequestsAdmin,
  useUsageServedBy,
  useUsageSummary,
  useUsageTimeline,
  useUsageTimelineStacked,
  useUsageTopModels,
  useUsageTopProviders,
  useUsageTopUsers,
  useUsageTruncationStats,
  errorLabel,
  type UsageRequestRowAdmin,
} from "@/lib/api/usage";
import type { UsageMetric, UsageTimelineStacked } from "@/lib/api/types";
import { useUserDirectory } from "@/lib/api/auth";
import { useUsageTopUsersMonth } from "@/lib/api/dashboard";
import { Paged } from "@/components/admin/Paged";

/**
 * Usage analytics. Six independent queries:
 *   - summary          (4 stat cards, MTD)
 *   - timeline         (per-day series, configurable metric + window)
 *   - top-users        (bar chart, configurable metric)
 *   - top-providers    (bar chart, fixed metric: tokens_total)
 *   - top-models       (bar chart, fixed metric: tokens_total)
 *   - by-month         (6-month bar, all metrics in one row)
 *
 * All refetch every 60s. Powered by /admin/usage/* on the gateway.
 */
export default function Usage() {
  const [metric, setMetric] = useState<UsageMetric>("cost_usd");
  const [days, setDays] = useState<number>(30);
  const [compareMode, setCompareMode] = useState<boolean>(false);
  // Window-based (last N days, where N varies with the `days` selector)
  // OR calendar-month-based (current calendar month, regardless of the
  // `days` value). The monthly view is useful for billing-aligned views;
  // the window view for short-term ops drilling.
  const [topUsersMode, setTopUsersMode] = useState<"window" | "monthly">("window");

  // User directory: one batch call shared across every chart on this
  // page that needs to label a user_id. No per-row fetch, no impact
  // on the gateway hot path.
  const userDir = useUserDirectory();
  const userLabel = (id: string) => {
    const u = userDir.data?.get(id);
    return u?.email || u?.display_name || shortId(id);
  };

  // Raw request feed: every event across every user, keyset-paginated
  // (never OFFSET - this table keeps every event forever). Its own
  // `days` window + filters, independent of the `days`/`metric`
  // selectors above: this is a drill-down audit log, not the same
  // aggregate the charts show.
  const [requestsDays, setRequestsDays] = useState<number>(7);
  const [requestFilters, setRequestFilters] = useState({
    userId: "", model: "", appId: "", sessionId: "",
  });
  const [requestCursors, setRequestCursors] = useState<(string | undefined)[]>([undefined]);
  const requestsCursor = requestCursors[requestCursors.length - 1];
  const requests = useUsageRequestsAdmin({
    limit: 50,
    days: requestsDays,
    cursor: requestsCursor,
    userId: requestFilters.userId || undefined,
    model: requestFilters.model || undefined,
    appId: requestFilters.appId || undefined,
    sessionId: requestFilters.sessionId || undefined,
  });
  // Any filter/window change invalidates every cursor already pushed -
  // always restart from page 1 rather than page into a now-inconsistent set.
  const resetRequestsPaging = () => setRequestCursors([undefined]);

  // Option sources for the filter pickers below - nobody should have to
  // type/remember a raw user_id or app_id by hand. Wide, fixed windows
  // (independent of every other selector on this page) so the picker
  // lists stay stable while the operator works.
  const userOptions = Array.from(userDir.data?.entries() ?? []).map(([id, u]) => ({
    value: id,
    label: u.email || u.display_name || id,
  }));
  const appDirectory = useUsageByApp(365, 200);
  const appOptions = (appDirectory.data?.apps ?? []).map((a) => ({ value: a.app_id, label: a.app_id }));
  const modelDirectory = useUsageTopModels(365, 200);
  const modelOptions = (modelDirectory.data?.models ?? []).map((m) => ({
    value: m.model,
    label: `${m.provider}/${m.model}`,
  }));

  const summary = useUsageSummary();
  // When compare mode is on we fetch double the window so the
  // earlier half = "previous period" and the later half = "current
  // period". One extra HTTP call total, ZERO heavy queries on the
  // gateway (timeline endpoint is already cheap). On off, behavior
  // is identical to before.
  const timelineDays = compareMode ? days * 2 : days;
  const timeline = useUsageTimeline(metric, timelineDays);
  const compareStats = compareMode
    ? splitCompareWindow(timeline.data?.series ?? [], days)
    : null;
  const topUsers = useUsageTopUsers(metric, days, 10);
  const topUsersMonth = useUsageTopUsersMonth();
  // Pick the right value to bar-chart depending on the selected metric.
  // The monthly endpoint exposes 3 metrics directly (event_count,
  // tokens_month, cost_month_usd); other metrics fall back to event_count.
  const topUsersMonthMapped = topUsersMonth.data?.rows.map((r) => {
    let value = 0;
    if (metric === "cost_usd") value = r.cost_month_usd;
    else if (metric === "tokens_total") value = r.tokens_month;
    else if (metric === "requests") value = r.event_count;
    else value = r.event_count;
    return { user_id: r.user_id, value };
  });
  // Unified shape so the chart renders the same way for both modes.
  const topUsersDisplay =
    topUsersMode === "monthly"
      ? { isLoading: topUsersMonth.isLoading, users: topUsersMonthMapped }
      : { isLoading: topUsers.isLoading, users: topUsers.data?.users };
  const topProviders = useUsageTopProviders(days, 10);
  const topModels = useUsageTopModels(days, 10);
  const byMonth = useUsageByMonth(6);
  const latency = useUsageLatencyStats(Math.min(days, 90));
  const errors = useUsageErrorBreakdown(Math.min(days, 90));
  const stacked = useUsageTimelineStacked("provider", metric, Math.min(days, 90), 6);
  const heatmap = useUsageHourlyHeatmap(Math.min(days, 90));
  const cacheStats = useUsageCacheStats(Math.min(days, 90));
  const failoverStats = useUsageFailoverStats(Math.min(days, 90), 8);
  const servedBy = useUsageServedBy(Math.min(days, 90), 12);
  const truncationStats = useUsageTruncationStats(Math.min(days, 90));

  const totals = summary.data?.totals;
  const fmt = (n: number | undefined) => formatMetric(metric, n ?? 0);

  return (
    <PageContainer className="max-w-[1600px]">
      <SectionHeader
        title="Usage"
        description="Consumption, refreshed every minute."
        action={
          <ExportButton
            rows={timeline.data?.series ?? []}
            filename={`usage-timeline-${metric}-${days}d`}
            columns={[
              { key: "date", label: "date" },
              { key: "value", label: metric },
            ]}
          />
        }
      />

      <div className={cn("grid grid-cols-2 gap-3", totals?.upstream_cost_usd !== undefined ? "md:grid-cols-4" : "md:grid-cols-3")}>
        <StatCard
          label="Active users"
          value={summary.data ? summary.data.active_users : "—"}
          hint="month-to-date"
          accent="primary"
        />
        <StatCard
          label="Requests"
          value={totals ? totals.requests.toLocaleString() : "—"}
          hint="month-to-date"
        />
        <StatCard
          label="Tokens"
          value={totals ? formatBigInt(totals.tokens_total) : "—"}
          hint="month-to-date"
          accent="accent"
        />
        <StatCard
          label="Read from cache"
          value={totals?.cache_hit_rate !== undefined ? `${(totals.cache_hit_rate * 100).toFixed(0)}%` : "—"}
          hint={totals?.cache_read_tokens !== undefined ? `${formatBigInt(totals.cache_read_tokens)} input tokens, month-to-date` : "month-to-date"}
          accent={totals?.cache_hit_rate === undefined ? undefined : totals.cache_hit_rate >= 0.5 ? "accent" : "warning"}
        />
        <StatCard
          label="Billed"
          value={totals ? `$${formatCostMTD(totals.billed_usd ?? totals.cost_usd)}` : "—"}
          hint="month-to-date, what your users pay"
          accent={totals && (totals.billed_usd ?? totals.cost_usd) > 100 ? "warning" : undefined}
        />
        <StatCard
          label="Cost per request"
          value={totals && totals.requests > 0 ? `$${formatCostMTD((totals.billed_usd ?? totals.cost_usd) / totals.requests)}` : "—"}
          hint="billed, on average, month-to-date"
        />
        {totals?.upstream_cost_usd !== undefined && (
          <>
            <StatCard
              label="Provider cost"
              value={`$${formatCostMTD(totals.upstream_cost_usd)}`}
              hint="month-to-date, what the providers charged"
            />
            <StatCard
              label="Margin"
              value={`$${formatCostMTD(totals.margin_usd ?? 0)}`}
              hint={
                totals.upstream_cost_usd > 0
                  ? `${(((totals.margin_usd ?? 0) / totals.upstream_cost_usd) * 100).toFixed(1)}% on cost`
                  : "month-to-date"
              }
              accent={(totals.margin_usd ?? 0) < 0 ? "destructive" : "primary"}
            />
          </>
        )}
      </div>

      {/* Filters */}
      <div className="surface mt-6 flex flex-wrap items-center gap-3 rounded-lg p-3">
        <span className="font-mono text-[10px] uppercase tracking-wider text-muted-foreground">
          metric
        </span>
        <Select value={metric} onValueChange={(v) => setMetric(v as UsageMetric)}>
          <SelectTrigger className="w-44 font-mono text-xs">
            <SelectValue />
          </SelectTrigger>
          <SelectContent>
            <SelectItem value="cost_usd" className="font-mono text-xs">cost_usd</SelectItem>
            <SelectItem value="requests" className="font-mono text-xs">requests</SelectItem>
            <SelectItem value="tokens_total" className="font-mono text-xs">tokens_total</SelectItem>
            <SelectItem value="tokens_input" className="font-mono text-xs">tokens_input</SelectItem>
            <SelectItem value="tokens_output" className="font-mono text-xs">tokens_output</SelectItem>
            <SelectItem value="messages" className="font-mono text-xs">messages</SelectItem>
          </SelectContent>
        </Select>

        <span className="ml-2 font-mono text-[10px] uppercase tracking-wider text-muted-foreground">
          window
        </span>
        <Select value={String(days)} onValueChange={(v) => setDays(Number(v))}>
          <SelectTrigger className="w-32 font-mono text-xs">
            <SelectValue />
          </SelectTrigger>
          <SelectContent>
            <SelectItem value="7">last 7 days</SelectItem>
            <SelectItem value="14">last 14 days</SelectItem>
            <SelectItem value="30">last 30 days</SelectItem>
            <SelectItem value="90">last 90 days</SelectItem>
          </SelectContent>
        </Select>

        <button
          type="button"
          onClick={() => setCompareMode((x) => !x)}
          title="Compare the current window to the same-length window immediately before it"
          className={`ml-2 rounded border px-2.5 py-1 font-mono text-[10px] uppercase tracking-wider transition ${
            compareMode
              ? "border-primary bg-primary/10 text-primary"
              : "border-border text-muted-foreground hover:bg-secondary/40"
          }`}
        >
          Δ compare
        </button>
      </div>

      {compareMode && compareStats && (
        <CompareStrip
          metric={metric}
          days={days}
          current={compareStats.current}
          previous={compareStats.previous}
        />
      )}

      {/* Charts: timeline + top users */}
      <div className="mt-4 grid items-start gap-4 lg:grid-cols-3">
        {/* Timeline */}
        <ChartCard
          eyebrow={`timeline · ${metric}`}
          subtitle={`${days}-day rolling window`}
          icon={Activity}
          className="lg:col-span-2"
        >
          {timeline.isLoading ? <ChartSkeleton /> : timeline.data?.series ? (
            <ResponsiveContainer width="100%" height="100%">
              <AreaChart data={timeline.data.series}>
                <defs>
                  <linearGradient id="colorVal" x1="0" y1="0" x2="0" y2="1">
                    <stop offset="0%" stopColor="hsl(var(--primary))" stopOpacity={0.4} />
                    <stop offset="100%" stopColor="hsl(var(--primary))" stopOpacity={0.05} />
                  </linearGradient>
                </defs>
                <CartesianGrid strokeDasharray="3 3" stroke="hsl(var(--border))" />
                <XAxis
                  dataKey="date"
                  tick={{ fontSize: 10, fontFamily: "monospace", fill: "hsl(var(--muted-foreground))" }}
                  tickLine={false}
                  axisLine={false}
                  tickFormatter={(d) => {
                    const date = new Date(d);
                    return `${date.getMonth() + 1}/${date.getDate()}`;
                  }}
                />
                <YAxis
                  tick={{ fontSize: 10, fontFamily: "monospace", fill: "hsl(var(--muted-foreground))" }}
                  tickLine={false}
                  axisLine={false}
                  tickFormatter={(v) => formatTickShort(metric, v)}
                />
                <Tooltip
                  contentStyle={tooltipStyle}
                  formatter={(v: number) => [fmt(v), metric]}
                />
                <Area
                  type="monotone"
                  dataKey="value"
                  stroke="hsl(var(--primary))"
                  strokeWidth={1.5}
                  fill="url(#colorVal)"
                />
              </AreaChart>
            </ResponsiveContainer>
          ) : <EmptyChart />}
        </ChartCard>

        {/* Top users */}
        <ChartCard
          eyebrow={`top users · ${metric}`}
          subtitle={topUsersMode === "monthly" ? "calendar month" : `last ${days} days`}
          icon={UsersIcon}
          action={
            <Select
              value={topUsersMode}
              onValueChange={(v) => setTopUsersMode(v as "window" | "monthly")}
            >
              <SelectTrigger className="h-7 w-28 text-[10px] font-mono">
                <SelectValue />
              </SelectTrigger>
              <SelectContent>
                <SelectItem value="window" className="text-xs">window ({days}d)</SelectItem>
                <SelectItem value="monthly" className="text-xs">monthly</SelectItem>
              </SelectContent>
            </Select>
          }
        >
          {topUsersDisplay.isLoading ? <ChartSkeleton /> : topUsersDisplay.users?.length ? (
            <ResponsiveContainer width="100%" height="100%">
              <BarChart
                data={topUsersDisplay.users.map((u) => ({
                  user: userLabel(u.user_id),
                  full: u.user_id,
                  value: u.value,
                }))}
                layout="vertical"
                margin={{ left: 20 }}
              >
                <CartesianGrid strokeDasharray="3 3" stroke="hsl(var(--border))" />
                <XAxis
                  type="number"
                  tick={{ fontSize: 10, fontFamily: "monospace", fill: "hsl(var(--muted-foreground))" }}
                  tickFormatter={(v) => formatTickShort(metric, v)}
                />
                <YAxis
                  dataKey="user"
                  type="category"
                  tick={{ fontSize: 10, fontFamily: "monospace", fill: "hsl(var(--muted-foreground))" }}
                  width={90}
                />
                <Tooltip
                  contentStyle={tooltipStyle}
                  formatter={(v: number) => [fmt(v), metric]}
                  labelFormatter={(_, payload) => payload?.[0]?.payload?.full ?? ""}
                />
                <Bar dataKey="value" fill="hsl(var(--accent))" />
              </BarChart>
            </ResponsiveContainer>
          ) : <EmptyChart />}
        </ChartCard>
      </div>

      {/* Charts: top providers + top models */}
      <div className="mt-4 grid items-start gap-4 lg:grid-cols-2">
        <ChartCard
          eyebrow="top providers"
          subtitle={`tokens · last ${days} days`}
          icon={Server}
          action={
            <ExportButton
              size="sm"
              variant="ghost"
              rows={topProviders.data?.providers ?? []}
              filename={`top-providers-${days}d`}
              columns={[
                { key: "provider", label: "provider" },
                { key: "tokens_total", label: "tokens_total" },
                { key: "requests", label: "requests" },
                { key: "cost_usd", label: "cost_usd" },
                { key: "users", label: "distinct_users" },
              ]}
            />
          }
        >
          {topProviders.isLoading ? <ChartSkeleton /> : topProviders.data?.providers?.length ? (
            <BreakdownTable
              rows={topProviders.data.providers.map((p) => ({
                key: p.provider,
                label: p.provider,
                tokens_total: p.tokens_total,
                requests: p.requests,
                cost_usd: p.cost_usd,
                users: p.users,
              }))}
            />
          ) : <EmptyChart />}
        </ChartCard>

        <ChartCard
          eyebrow="top models"
          subtitle={`tokens · last ${days} days`}
          icon={Boxes}
          action={
            <ExportButton
              size="sm"
              variant="ghost"
              rows={topModels.data?.models ?? []}
              filename={`top-models-${days}d`}
              columns={[
                { key: "model", label: "model" },
                { key: "provider", label: "provider" },
                { key: "tokens_total", label: "tokens_total" },
                { key: "requests", label: "requests" },
                { key: "cost_usd", label: "cost_usd" },
                { key: "users", label: "distinct_users" },
              ]}
            />
          }
        >
          {topModels.isLoading ? <ChartSkeleton /> : topModels.data?.models?.length ? (
            <BreakdownTable
              rows={topModels.data.models.map((m) => ({
                key: m.model,
                label: m.model,
                sublabel: m.provider !== "unknown" ? m.provider : undefined,
                tokens_total: m.tokens_total,
                requests: m.requests,
                cost_usd: m.cost_usd,
                users: m.users,
              }))}
            />
          ) : <EmptyChart />}
        </ChartCard>
      </div>

      {/* Charts: stacked timeline + latency */}
      <div className="mt-4 grid items-start gap-4 lg:grid-cols-2">
        <ChartCard
          eyebrow="timeline by provider (stacked)"
          subtitle={`${stacked.data?.metric ?? "tokens"} · last ${Math.min(days, 90)} days`}
          icon={Layers3}
        >
          {stacked.isLoading ? <ChartSkeleton /> : stacked.data?.series?.length ? (
            <ResponsiveContainer width="100%" height="100%">
              <BarChart data={pivotStacked(stacked.data)}>
                <CartesianGrid strokeDasharray="3 3" stroke="hsl(var(--border))" />
                <XAxis
                  dataKey="date"
                  tick={{ fontSize: 10, fontFamily: "monospace", fill: "hsl(var(--muted-foreground))" }}
                  tickLine={false}
                  axisLine={false}
                  tickFormatter={(d) => {
                    const date = new Date(d);
                    return `${date.getMonth() + 1}/${date.getDate()}`;
                  }}
                />
                <YAxis
                  tick={{ fontSize: 10, fontFamily: "monospace", fill: "hsl(var(--muted-foreground))" }}
                  tickLine={false}
                  axisLine={false}
                  tickFormatter={(v) => formatTickShort(stacked.data?.metric ?? "tokens_total", v)}
                />
                <Tooltip contentStyle={tooltipStyle} />
                {(stacked.data.top_dimensions.concat(["other"])).map((dim, i) => (
                  <Bar
                    key={dim}
                    dataKey={dim}
                    stackId="a"
                    fill={STACK_COLORS[i % STACK_COLORS.length]}
                  />
                ))}
              </BarChart>
            </ResponsiveContainer>
          ) : <EmptyChart />}
        </ChartCard>

        <ChartCard
          eyebrow="latency by provider"
          subtitle={`p50 / p95 / p99 · last ${Math.min(days, 90)} days`}
          icon={Timer}
        >
          {latency.isLoading ? <ChartSkeleton /> : latency.data?.providers?.length ? (
            <LatencyTable rows={latency.data.providers} />
          ) : <EmptyChart />}
        </ChartCard>
      </div>

      {/* Charts: errors + heatmap */}
      <div className="mt-4 grid items-start gap-4 lg:grid-cols-2">
        <ChartCard
          eyebrow="errors by provider"
          subtitle={
            errors.data
              ? `${errors.data.errors.reduce((s, e) => s + e.count, 0)} errors / ${errors.data.total_requests} requests · last ${Math.min(days, 90)} days`
              : `last ${Math.min(days, 90)} days`
          }
          icon={AlertTriangle}
        >
          {errors.isLoading ? <ChartSkeleton /> : errors.data?.errors?.length ? (
            <ErrorsTable rows={errors.data.errors} total={errors.data.total_requests} />
          ) : (
            <div className="flex h-full w-full items-center justify-center font-mono text-xs text-muted-foreground">
              no errors in window
            </div>
          )}
        </ChartCard>

        <ChartCard
          eyebrow="hourly heatmap (UTC)"
          subtitle={`requests by day-of-week × hour · last ${Math.min(days, 90)} days`}
          icon={Activity}
        >
          {heatmap.isLoading ? <ChartSkeleton /> : heatmap.data?.cells ? (
            <Heatmap cells={heatmap.data.cells} />
          ) : <EmptyChart />}
        </ChartCard>
      </div>

      {/* Charts: observability — cache, failover, served-by, truncation */}
      <div className="mt-4 grid grid-cols-1 gap-4 lg:grid-cols-2">
        <ChartCard
          eyebrow="response cache"
          subtitle={`hit rate · last ${Math.min(days, 90)} days`}
          icon={Database}
        >
          {cacheStats.isLoading ? <ChartSkeleton /> : cacheStats.data ? (
            <CacheStatsPanel data={cacheStats.data} />
          ) : <EmptyChart />}
        </ChartCard>

        <ChartCard
          eyebrow="cross-provider failover"
          subtitle={`% requests that walked beyond primary · last ${Math.min(days, 90)} days`}
          icon={Network}
        >
          {failoverStats.isLoading ? <ChartSkeleton /> : failoverStats.data ? (
            <FailoverStatsPanel data={failoverStats.data} />
          ) : <EmptyChart />}
        </ChartCard>

        <ChartCard
          eyebrow="served-by"
          subtitle={`who actually answered, including via failover · last ${Math.min(days, 90)} days`}
          icon={Zap}
        >
          {servedBy.isLoading ? <ChartSkeleton /> : servedBy.data?.served_by?.length ? (
            <ServedByTable rows={servedBy.data.served_by} />
          ) : <EmptyChart />}
        </ChartCard>

        <ChartCard
          eyebrow="auto-truncation"
          subtitle={`Mode 2 head_drop activations · last ${Math.min(days, 90)} days`}
          icon={Scissors}
        >
          {truncationStats.isLoading ? <ChartSkeleton /> : truncationStats.data ? (
            <TruncationStatsPanel data={truncationStats.data} />
          ) : <EmptyChart />}
        </ChartCard>
      </div>

      {/* Charts: by month */}
      <div className="mt-4">
        <ChartCard
          eyebrow="monthly trend"
          subtitle="last 6 months · all metrics"
          icon={Activity}
        >
          {byMonth.isLoading ? <ChartSkeleton /> : byMonth.data?.series?.length ? (
            <ResponsiveContainer width="100%" height="100%">
              <BarChart data={byMonth.data.series}>
                <CartesianGrid strokeDasharray="3 3" stroke="hsl(var(--border))" />
                <XAxis
                  dataKey="month"
                  tick={{ fontSize: 10, fontFamily: "monospace", fill: "hsl(var(--muted-foreground))" }}
                  tickLine={false}
                  axisLine={false}
                  tickFormatter={(d) => {
                    const date = new Date(d);
                    return date.toLocaleDateString("en", { month: "short", year: "2-digit" });
                  }}
                />
                <YAxis
                  yAxisId="tokens"
                  orientation="left"
                  tick={{ fontSize: 10, fontFamily: "monospace", fill: "hsl(var(--muted-foreground))" }}
                  tickLine={false}
                  axisLine={false}
                  tickFormatter={formatBigInt}
                />
                <YAxis
                  yAxisId="cost"
                  orientation="right"
                  tick={{ fontSize: 10, fontFamily: "monospace", fill: "hsl(var(--muted-foreground))" }}
                  tickLine={false}
                  axisLine={false}
                  tickFormatter={(v) => `$${formatCostMTD(v)}`}
                />
                <Tooltip
                  contentStyle={tooltipStyle}
                  formatter={(v: number, name: string) => {
                    if (name === "cost_usd") return [`$${formatCostMTD(v)}`, name];
                    if (name === "tokens_total") return [formatBigInt(v), name];
                    return [v.toLocaleString(), name];
                  }}
                />
                <Bar yAxisId="tokens" dataKey="tokens_total" fill="hsl(var(--primary))" name="tokens_total" />
                <Bar yAxisId="cost" dataKey="cost_usd" fill="hsl(var(--accent))" name="cost_usd" />
              </BarChart>
            </ResponsiveContainer>
          ) : <EmptyChart />}
        </ChartCard>
      </div>

      {/* Raw request feed - every event, every user, one row each */}
      <section className="mt-6 rounded-lg border border-border/40 bg-card/30 p-5">
        <header className="mb-4 flex flex-wrap items-center justify-between gap-3">
          <div>
            <div className="font-mono text-[10px] uppercase tracking-[0.18em] text-muted-foreground">
              requests
            </div>
            <h3 className="text-lg font-semibold tracking-tight">
              <Activity className="mr-1 inline h-4 w-4" />
              Every request, one row each
            </h3>
          </div>
          <Select
            value={String(requestsDays)}
            onValueChange={(v) => { setRequestsDays(Number(v)); resetRequestsPaging(); }}
          >
            <SelectTrigger className="h-8 w-32 font-mono text-xs">
              <SelectValue />
            </SelectTrigger>
            <SelectContent>
              <SelectItem value="1">1 day</SelectItem>
              <SelectItem value="7">7 days</SelectItem>
              <SelectItem value="30">30 days</SelectItem>
              <SelectItem value="90">90 days</SelectItem>
              <SelectItem value="365">365 days</SelectItem>
            </SelectContent>
          </Select>
        </header>

        {/* Filters - pick from what actually exists, never type a raw id */}
        <div className="mb-4 flex flex-wrap items-end gap-3">
          <SearchPicker
            label="user"
            placeholder="Any user"
            options={userOptions}
            value={requestFilters.userId}
            onSelect={(v) => { setRequestFilters((f) => ({ ...f, userId: v })); resetRequestsPaging(); }}
          />
          <SearchPicker
            label="model"
            placeholder="Any model"
            options={modelOptions}
            value={requestFilters.model}
            onSelect={(v) => { setRequestFilters((f) => ({ ...f, model: v })); resetRequestsPaging(); }}
          />
          <SearchPicker
            label="app"
            placeholder="Any app"
            options={appOptions}
            value={requestFilters.appId}
            onSelect={(v) => { setRequestFilters((f) => ({ ...f, appId: v })); resetRequestsPaging(); }}
          />
          <FilterField
            label="session_id"
            value={requestFilters.sessionId}
            onChange={(v) => setRequestFilters((f) => ({ ...f, sessionId: v }))}
            onCommit={resetRequestsPaging}
          />
          {(requestFilters.userId || requestFilters.model || requestFilters.appId || requestFilters.sessionId) && (
            <Button
              variant="ghost"
              size="sm"
              className="font-mono text-xs text-muted-foreground"
              onClick={() => {
                setRequestFilters({ userId: "", model: "", appId: "", sessionId: "" });
                resetRequestsPaging();
              }}
            >
              clear filters
            </Button>
          )}
        </div>

        {/* Aggregate strip - describes exactly the rows below, same
            filters + window, never a wider or narrower set. Compact
            cards on purpose: 8 of these side by side, not 4. */}
        {requests.data?.summary && (
          <div className="mb-4 grid grid-cols-2 gap-2 sm:grid-cols-4 lg:grid-cols-8">
            <MiniStat label="requests" value={requests.data.summary.requests.toLocaleString()} />
            <MiniStat label="cost" value={`$${requests.data.summary.cost_usd.toFixed(2)}`} accent="primary" />
            <MiniStat label="tokens in" value={formatBigInt(requests.data.summary.prompt_tokens)} />
            <MiniStat label="tokens out" value={formatBigInt(requests.data.summary.completion_tokens)} />
            <MiniStat
              label="cache r/w"
              value={`${formatBigInt(requests.data.summary.cache_read_tokens)}/${formatBigInt(requests.data.summary.cache_write_tokens)}`}
              accent="accent"
            />
            <MiniStat label="avg latency" value={`${requests.data.summary.avg_latency_ms.toFixed(0)}ms`} />
            <MiniStat
              label="errors"
              value={requests.data.summary.errors.toLocaleString()}
              accent={requests.data.summary.errors > 0 ? "destructive" : undefined}
            />
            <MiniStat label="users/models" value={`${requests.data.summary.distinct_users}/${requests.data.summary.distinct_models}`} />
          </div>
        )}

        {requests.isLoading && !requests.data ? (
          <div className="font-mono text-xs text-muted-foreground">Loading...</div>
        ) : requests.data?.items?.length ? (
          <>
            {/* Bounded height: this is a live feed over a window that can
                run to thousands of rows - the table scrolls internally
                (sticky header included), the page around it never grows
                with it. */}
            <RequestsTable rows={requests.data.items} userLabel={userLabel} maxHeight="520px" />
            <div className="mt-3 flex items-center justify-between">
              <div className="font-mono text-xs text-muted-foreground">
                page {requestCursors.length} · {requests.data.items.length} rows
                {requests.data.summary && ` of ~${requests.data.summary.requests.toLocaleString()} in window`}
              </div>
              <div className="flex gap-2">
                <Button
                  variant="outline"
                  size="sm"
                  className="font-mono text-xs"
                  disabled={requestCursors.length <= 1}
                  onClick={() => setRequestCursors((c) => c.slice(0, -1))}
                >
                  ← previous
                </Button>
                <Button
                  variant="outline"
                  size="sm"
                  className="font-mono text-xs"
                  disabled={!requests.data.has_more || requests.isFetching}
                  onClick={() =>
                    requests.data?.next_cursor &&
                    setRequestCursors((c) => [...c, requests.data!.next_cursor])
                  }
                >
                  {requests.isFetching ? "loading..." : "next →"}
                </Button>
              </div>
            </div>
          </>
        ) : (
          <div className="font-mono text-xs text-muted-foreground">
            No requests match these filters in the last {requestsDays} day{requestsDays !== 1 ? "s" : ""}.
          </div>
        )}
      </section>
    </PageContainer>
  );
}

// Compact aggregate card - StatCard is sized for a 4-up row; this row
// has 8, side by side, so it needs its own smaller footprint (text-base
// instead of text-2xl, tight padding) rather than the same big number.
function MiniStat({
  label,
  value,
  accent,
}: {
  label: string;
  value: string | number;
  accent?: "primary" | "accent" | "destructive";
}) {
  const accentClass =
    accent === "primary" ? "text-primary" : accent === "accent" ? "text-accent" : accent === "destructive" ? "text-destructive" : "text-foreground";
  return (
    <div className="rounded-md border border-border/30 bg-background/40 px-2.5 py-2">
      <div className="truncate font-mono text-[9px] uppercase tracking-wider text-muted-foreground">{label}</div>
      <div className={cn("mt-0.5 truncate font-mono text-sm font-semibold tabular-nums", accentClass)}>{value}</div>
    </div>
  );
}

// Search-then-pick filter, backed by whatever the dashboard already
// knows exists (users from the directory, apps/models from their own
// usage breakdowns) - the operator picks from a real list instead of
// typing/remembering a raw id.
function FilterField({
  label,
  value,
  onChange,
  onCommit,
}: {
  label: string;
  value: string;
  onChange: (v: string) => void;
  onCommit: () => void;
}) {
  return (
    <div className="flex flex-col gap-1">
      <label className="font-mono text-[10px] uppercase tracking-wider text-muted-foreground">
        {label}
      </label>
      <Input
        value={value}
        onChange={(e) => onChange(e.target.value)}
        onBlur={onCommit}
        onKeyDown={(e) => { if (e.key === "Enter") onCommit(); }}
        placeholder={`filter by ${label}`}
        className="h-8 w-44 font-mono text-xs"
      />
    </div>
  );
}

// ── Card wrapper ────────────────────────────────────────────────

function ChartCard({
  eyebrow,
  subtitle,
  icon: Icon,
  className,
  children,
  action,
}: {
  eyebrow: string;
  subtitle?: string;
  icon: React.ComponentType<{ className?: string }>;
  className?: string;
  children: React.ReactNode;
  action?: React.ReactNode;
}) {
  return (
    <div className={`surface rounded-lg ${className ?? ""}`}>
      <div className="flex items-center justify-between border-b border-border px-4 py-3">
        <div>
          <div className="font-mono text-[10px] uppercase tracking-wider text-muted-foreground">
            {eyebrow}
          </div>
          {subtitle && <div className="mt-0.5 text-sm">{subtitle}</div>}
        </div>
        <div className="flex items-center gap-2">
          {action}
          <Icon className="h-4 w-4 text-muted-foreground" />
        </div>
      </div>
      <div className="h-72 p-3">{children}</div>
    </div>
  );
}

// ── Breakdown table (used for top providers / top models) ──────

interface BreakdownRow {
  key: string;
  label: string;
  sublabel?: string;
  tokens_total: number;
  requests: number;
  cost_usd: number;
  users: number;
}

function BreakdownTable({ rows }: { rows: BreakdownRow[] }) {
  const max = Math.max(...rows.map((r) => r.tokens_total), 1);
  return (
    <div className="h-full overflow-y-auto pr-1">
      <div className="divide-y divide-border">
        {rows.map((r) => {
          const pct = (r.tokens_total / max) * 100;
          return (
            <div key={r.key} className="py-2">
              <div className="flex items-baseline justify-between gap-2">
                <div className="min-w-0 flex-1">
                  <div className="truncate font-mono text-xs text-foreground">
                    {r.label}
                  </div>
                  {r.sublabel && (
                    <div className="truncate font-mono text-[10px] text-muted-foreground">
                      {r.sublabel}
                    </div>
                  )}
                </div>
                <div className="font-mono text-xs tabular-nums text-foreground">
                  {formatBigInt(r.tokens_total)}
                </div>
              </div>
              <div className="mt-1 h-1 w-full rounded-full bg-secondary">
                <div
                  className="h-full rounded-full bg-primary"
                  style={{ width: `${pct}%` }}
                />
              </div>
              <div className="mt-1 flex justify-between font-mono text-[10px] text-muted-foreground tabular-nums">
                <span>{r.requests.toLocaleString()} req</span>
                <span>${r.cost_usd.toFixed(4)}</span>
                <span title="distinct users who hit this provider/model in the window">
                  {r.users} distinct user{r.users !== 1 ? "s" : ""}
                </span>
              </div>
            </div>
          );
        })}
      </div>
    </div>
  );
}

// ── Stacked timeline helpers ──────────────────────────────────

const STACK_COLORS = [
  "hsl(var(--primary))",
  "hsl(var(--accent))",
  "hsl(180 70% 50%)",
  "hsl(280 70% 60%)",
  "hsl(40 80% 55%)",
  "hsl(0 70% 60%)",
  "hsl(120 50% 50%)",
];

function pivotStacked(data: UsageTimelineStacked): Array<Record<string, number | string>> {
  const byDate: Record<string, Record<string, number | string>> = {};
  for (const r of data.series) {
    if (!byDate[r.date]) byDate[r.date] = { date: r.date };
    const cur = (byDate[r.date][r.dimension] as number | undefined) ?? 0;
    byDate[r.date][r.dimension] = cur + r.value;
  }
  return Object.values(byDate).sort((a, b) =>
    String(a.date).localeCompare(String(b.date)),
  );
}

// ── Latency table ─────────────────────────────────────────────

interface LatencyRow {
  provider: string;
  samples: number;
  p50_ms: number;
  p95_ms: number;
  p99_ms: number;
  max_ms: number;
}

function LatencyTable({ rows }: { rows: LatencyRow[] }) {
  return (
    <div className="h-full overflow-y-auto">
      <Paged rows={rows}>{(pageRows) => (
      <table className="w-full font-mono text-xs">
        <thead className="text-muted-foreground">
          <tr className="border-b border-border">
            <th className="px-2 py-2 text-left">provider</th>
            <th className="px-2 py-2 text-right">samples</th>
            <th className="px-2 py-2 text-right">p50</th>
            <th className="px-2 py-2 text-right">p95</th>
            <th className="px-2 py-2 text-right">p99</th>
            <th className="px-2 py-2 text-right">max</th>
          </tr>
        </thead>
        <tbody>
          {pageRows.map((r) => (
            <tr key={r.provider} className="border-b border-border/50 last:border-b-0">
              <td className="px-2 py-2 text-foreground">{r.provider}</td>
              <td className="px-2 py-2 text-right tabular-nums">{r.samples.toLocaleString()}</td>
              <td className="px-2 py-2 text-right tabular-nums">{formatMs(r.p50_ms)}</td>
              <td className="px-2 py-2 text-right tabular-nums">{formatMs(r.p95_ms)}</td>
              <td className="px-2 py-2 text-right tabular-nums">{formatMs(r.p99_ms)}</td>
              <td className="px-2 py-2 text-right tabular-nums text-muted-foreground">
                {formatMs(r.max_ms)}
              </td>
            </tr>
          ))}
        </tbody>
      </table>
      )}</Paged>
    </div>
  );
}

function formatMs(ms: number): string {
  if (ms >= 1000) return `${(ms / 1000).toFixed(1)}s`;
  return `${ms}ms`;
}

// ── Errors table ──────────────────────────────────────────────

interface ErrorRow {
  provider: string;
  error_class: string;
  count: number;
}

function ErrorsTable({ rows, total }: { rows: ErrorRow[]; total: number }) {
  const max = Math.max(...rows.map((r) => r.count), 1);
  return (
    <div className="h-full overflow-y-auto">
      <div className="divide-y divide-border">
        {rows.map((r, i) => {
          const pct = (r.count / max) * 100;
          const errRate = total > 0 ? (r.count / total) * 100 : 0;
          return (
            <div key={`${r.provider}:${r.error_class}:${i}`} className="py-2">
              <div className="flex items-baseline justify-between gap-2">
                <div className="min-w-0 flex-1">
                  <div className="truncate font-mono text-xs text-foreground">
                    {r.error_class}
                  </div>
                  <div className="truncate font-mono text-[10px] text-muted-foreground">
                    {r.provider}
                  </div>
                </div>
                <div className="font-mono text-xs tabular-nums text-foreground">
                  {r.count.toLocaleString()}
                </div>
              </div>
              <div className="mt-1 h-1 w-full rounded-full bg-secondary">
                <div
                  className="h-full rounded-full bg-destructive"
                  style={{ width: `${pct}%` }}
                />
              </div>
              <div className="mt-1 flex justify-between font-mono text-[10px] text-muted-foreground tabular-nums">
                <span>{errRate.toFixed(2)}% of all requests</span>
              </div>
            </div>
          );
        })}
      </div>
    </div>
  );
}

// ── Heatmap (24h × 7-day-of-week) ─────────────────────────────

interface HeatmapCell {
  dow: number;
  hour: number;
  requests: number;
  tokens: number;
}

const DOW_LABELS = ["", "Mon", "Tue", "Wed", "Thu", "Fri", "Sat", "Sun"];

function Heatmap({ cells }: { cells: HeatmapCell[] }) {
  const max = Math.max(...cells.map((c) => c.requests), 1);
  const grid: HeatmapCell[][] = [];
  for (let dow = 1; dow <= 7; dow++) {
    grid.push(cells.filter((c) => c.dow === dow).sort((a, b) => a.hour - b.hour));
  }
  return (
    <div className="h-full overflow-auto">
      <div className="inline-grid gap-px font-mono text-[9px]" style={{ gridTemplateColumns: `auto repeat(24, minmax(14px, 1fr))` }}>
        {/* hour headers */}
        <div className="text-muted-foreground px-1" />
        {Array.from({ length: 24 }, (_, h) => (
          <div key={`h${h}`} className="text-center text-muted-foreground" style={{ minWidth: 14 }}>
            {h % 6 === 0 ? h : ""}
          </div>
        ))}
        {/* rows: one per day-of-week */}
        {grid.map((row, idx) => (
          <Fragment key={`row-${idx}`}>
            <div className="text-muted-foreground px-1 py-1">
              {DOW_LABELS[idx + 1]}
            </div>
            {row.map((c) => {
              const intensity = c.requests / max;
              const bg = c.requests === 0
                ? "hsl(var(--secondary))"
                : `hsla(var(--primary-h, 220) 80% 50% / ${0.15 + intensity * 0.85})`;
              return (
                <div
                  key={`c-${c.dow}-${c.hour}`}
                  title={`${DOW_LABELS[c.dow]} ${c.hour}:00 - ${c.requests} req · ${formatBigInt(c.tokens)} tokens`}
                  className="aspect-square rounded-sm transition-opacity hover:opacity-80"
                  style={{ background: bg, minHeight: 14 }}
                />
              );
            })}
          </Fragment>
        ))}
      </div>
    </div>
  );
}

// ── helpers ────────────────────────────────────────────────────

const tooltipStyle = {
  background: "hsl(var(--popover))",
  border: "1px solid hsl(var(--border))",
  fontFamily: "monospace",
  fontSize: 11,
};

function ChartSkeleton() {
  return (
    <div className="flex h-full w-full items-center justify-center font-mono text-xs text-muted-foreground">
      loading chart…
    </div>
  );
}

function EmptyChart() {
  return (
    <div className="flex h-full w-full items-center justify-center font-mono text-xs text-muted-foreground">
      no data in window
    </div>
  );
}

function shortId(id: string): string {
  if (id.length <= 10) return id;
  return id.slice(0, 8) + "…";
}

function formatMetric(metric: UsageMetric, v: number): string {
  if (metric === "cost_usd") return `$${v.toFixed(6)}`;
  if (metric.startsWith("tokens")) return v.toLocaleString();
  return v.toLocaleString();
}

function formatTickShort(metric: UsageMetric, v: number): string {
  if (metric === "cost_usd") return `$${formatCostMTD(v)}`;
  return formatBigInt(v);
}

function formatBigInt(n: number): string {
  if (n >= 1e9) return `${(n / 1e9).toFixed(1)}B`;
  if (n >= 1e6) return `${(n / 1e6).toFixed(1)}M`;
  if (n >= 1e3) return `${(n / 1e3).toFixed(1)}k`;
  return String(Math.round(n));
}

/**
 * Adaptive cost formatter for the month-to-date stat card.
 *
 * Old behaviour was ``toFixed(2)`` which hid sub-cent values entirely
 * (a $0.0042 month-to-date showed as "$0.00"). Gateway tracks cost at
 * 6-8 decimal precision, so we scale the display:
 *
 *   $ >= 100      -> 2 decimals ("$1,234.56")  - readable totals
 *   $ >= 1        -> 4 decimals ("$3.4521")    - mid-tier visibility
 *   $ <  1        -> 6 decimals ("$0.004321")  - free-tier / debug
 */
function formatCostMTD(n: number): string {
  if (n >= 100) return n.toFixed(2);
  if (n >= 1) return n.toFixed(4);
  return n.toFixed(6);
}

// ── Compare-window helpers ─────────────────────────────────────────
//
// We fetch days*2 timeline points then split them in half: the OLDER
// half is "previous period", the NEWER half is "current period". The
// only assumption is that the timeline endpoint returns one point per
// day in chronological order, which it does (verified: timeline series
// is sorted ASC by date).

function splitCompareWindow(
  series: { date: string; value: number }[],
  days: number,
): { current: number; previous: number } {
  if (series.length === 0) return { current: 0, previous: 0 };
  // Defensive sort by date so we don't depend on backend ordering.
  const sorted = [...series].sort((a, b) =>
    a.date < b.date ? -1 : a.date > b.date ? 1 : 0,
  );
  const total = sorted.length;
  const half = Math.min(days, Math.floor(total / 2));
  const current = sorted.slice(total - half).reduce((s, p) => s + (p.value || 0), 0);
  const previous = sorted.slice(total - half * 2, total - half)
    .reduce((s, p) => s + (p.value || 0), 0);
  return { current, previous };
}

function CompareStrip({
  metric,
  days,
  current,
  previous,
}: {
  metric: UsageMetric;
  days: number;
  current: number;
  previous: number;
}) {
  const delta = current - previous;
  // Cost / requests / tokens going UP is usually bad for ops (more
  // spend) but neutral for product growth, so we don't colour with
  // semantic meaning. We just show the sign clearly.
  const pct = previous > 0 ? (delta / previous) * 100 : null;
  const arrow = delta > 0 ? "▲" : delta < 0 ? "▼" : "▬";
  const color =
    delta > 0
      ? "text-warning"
      : delta < 0
        ? "text-success"
        : "text-muted-foreground";

  return (
    <div className="surface mt-3 grid grid-cols-1 gap-3 rounded-lg p-3 md:grid-cols-3">
      <div>
        <div className="font-mono text-[10px] uppercase tracking-wider text-muted-foreground">
          current · last {days}d
        </div>
        <div className="mt-1 font-mono text-lg font-semibold tabular-nums">
          {formatMetric(metric, current)}
        </div>
      </div>
      <div>
        <div className="font-mono text-[10px] uppercase tracking-wider text-muted-foreground">
          previous · {days}d before that
        </div>
        <div className="mt-1 font-mono text-lg font-semibold tabular-nums text-muted-foreground">
          {formatMetric(metric, previous)}
        </div>
      </div>
      <div>
        <div className="font-mono text-[10px] uppercase tracking-wider text-muted-foreground">
          delta
        </div>
        <div className={`mt-1 font-mono text-lg font-semibold tabular-nums ${color}`}>
          {arrow} {pct === null
            ? "n/a"
            : `${pct >= 0 ? "+" : ""}${pct.toFixed(1)}%`}
          <span className="ml-2 text-xs text-muted-foreground">
            ({delta >= 0 ? "+" : ""}{formatMetric(metric, delta)})
          </span>
        </div>
      </div>
    </div>
  );
}

// ── Observability widget panels ─────────────────────────────────────

import type {
  UsageCacheStats,
  UsageFailoverStats,
  UsageServedBy,
  UsageTruncationStats,
} from "@/lib/api/usage";

function CacheStatsPanel({ data }: { data: UsageCacheStats }) {
  const pct = (data.hit_rate * 100).toFixed(1);
  return (
    <div className="flex h-full w-full flex-col gap-3 p-2">
      <div className="flex items-baseline gap-3">
        <span className="font-mono text-3xl font-semibold text-primary">
          {pct}%
        </span>
        <span className="text-xs text-muted-foreground">
          {data.cache_hits.toLocaleString()} hits · {data.total_requests.toLocaleString()} requests
        </span>
      </div>
      {data.timeline.length > 0 ? (
        <ResponsiveContainer width="100%" height={120}>
          <AreaChart data={data.timeline}>
            <defs>
              <linearGradient id="cacheRate" x1="0" y1="0" x2="0" y2="1">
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
              tickFormatter={(v: number) => `${(v * 100).toFixed(0)}%`}
              domain={[0, 1]}
            />
            <Tooltip
              labelFormatter={(v) => `${v}`}
              formatter={(v: number) => [`${(v * 100).toFixed(1)}%`, "hit rate"]}
              contentStyle={{ backgroundColor: "hsl(var(--popover))", border: "1px solid hsl(var(--border))", fontSize: 11, fontFamily: "monospace" }}
            />
            <Area
              type="monotone"
              dataKey="hit_rate"
              stroke="hsl(var(--primary))"
              fill="url(#cacheRate)"
              strokeWidth={2}
            />
          </AreaChart>
        </ResponsiveContainer>
      ) : (
        <EmptyChart />
      )}
    </div>
  );
}

function FailoverStatsPanel({ data }: { data: UsageFailoverStats }) {
  const pct = (data.failover_rate * 100).toFixed(1);
  return (
    <div className="flex h-full w-full flex-col gap-3 p-2">
      <div className="flex items-baseline gap-3">
        <span className="font-mono text-3xl font-semibold text-accent">
          {pct}%
        </span>
        <span className="text-xs text-muted-foreground">
          {data.failover_requests.toLocaleString()} fallbacks · {data.total_requests.toLocaleString()} requests
        </span>
      </div>
      <div className="grid grid-cols-2 gap-3 text-xs">
        <div>
          <div className="mb-1 font-mono text-[10px] uppercase tracking-wider text-muted-foreground">
            failing primaries
          </div>
          <ProviderBars rows={data.failing_providers} colorVar="--destructive" />
        </div>
        <div>
          <div className="mb-1 font-mono text-[10px] uppercase tracking-wider text-muted-foreground">
            saved by
          </div>
          <ProviderBars rows={data.saved_by} colorVar="--primary" />
        </div>
      </div>
    </div>
  );
}

function ProviderBars({
  rows,
  colorVar,
}: {
  rows: { provider: string; events: number }[];
  colorVar: string;
}) {
  const max = Math.max(1, ...rows.map((r) => r.events));
  if (rows.length === 0) {
    return <div className="font-mono text-[10px] text-muted-foreground">none</div>;
  }
  return (
    <div className="flex flex-col gap-1">
      {rows.slice(0, 5).map((r) => (
        <div key={r.provider} className="flex items-center gap-2">
          <span className="w-20 truncate font-mono text-[11px] text-foreground">
            {r.provider}
          </span>
          <div className="relative h-2 flex-1 rounded bg-muted/40">
            <div
              className="absolute left-0 top-0 h-full rounded"
              style={{
                width: `${(r.events / max) * 100}%`,
                backgroundColor: `hsl(var(${colorVar}))`,
              }}
            />
          </div>
          <span className="w-10 text-right font-mono text-[10px] text-muted-foreground">
            {r.events}
          </span>
        </div>
      ))}
    </div>
  );
}

function RequestsTable({
  rows,
  userLabel,
  maxHeight,
}: {
  rows: UsageRequestRowAdmin[];
  userLabel: (id: string) => string;
  maxHeight?: string;
}) {
  return (
    <TableScroll surface={false} maxHeight={maxHeight}>
      {/* table-fixed + percentage widths: long content (email, model id,
          session id...) wraps inside its own column instead of forcing
          the whole table wider - the layout adapts to the container
          instead of the container adapting to the widest cell. */}
      <table className="w-full min-w-[860px] table-fixed text-base">
        <thead className="sticky top-0 z-10 bg-card">
          <tr className="border-b border-border/30 text-left font-mono text-xs uppercase tracking-wider text-muted-foreground">
            <th className="w-[11%] px-3 pb-2 font-normal">time</th>
            <th className="w-[13%] px-3 pb-2 font-normal">user</th>
            <th className="w-[13%] px-3 pb-2 font-normal">model</th>
            <th className="w-[10%] px-3 pb-2 font-normal">app</th>
            <th className="w-[9%] px-3 pb-2 font-normal">agent</th>
            <th className="w-[10%] px-3 pb-2 font-normal">session</th>
            <th className="w-[9%] px-3 pb-2 text-right font-normal">tokens in/out</th>
            <th className="w-[8%] px-3 pb-2 text-right font-normal">cache r/w</th>
            <th className="w-[6%] px-3 pb-2 text-right font-normal">latency</th>
            <th className="w-[7%] px-3 pb-2 text-right font-normal">cost</th>
            <th className="w-[4%] px-3 pb-2 font-normal">status</th>
          </tr>
        </thead>
        <tbody className="font-mono text-sm">
          {rows.map((ev) => (
            <tr key={ev.id} className="border-b border-border/10 align-top hover:bg-muted/20">
              <td className="whitespace-normal break-words px-3 py-2 text-muted-foreground">
                {new Date(ev.created_at).toLocaleString()}
              </td>
              <td className="whitespace-normal break-words px-3 py-2">
                <Link to={`/users/${encodeURIComponent(ev.user_id)}`} className="text-primary hover:underline">
                  {userLabel(ev.user_id)}
                </Link>
              </td>
              <td className="whitespace-normal break-words px-3 py-2">{ev.provider}/{ev.model}</td>
              <td className="whitespace-normal break-words px-3 py-2">
                {ev.app_id ? (
                  <Link to={`/apps/${encodeURIComponent(ev.app_id)}`} className="text-primary hover:underline">
                    {ev.app_id}
                  </Link>
                ) : <span className="text-muted-foreground">-</span>}
              </td>
              <td className="whitespace-normal break-words px-3 py-2 text-muted-foreground">
                {ev.agent_id ?? "-"}
                {ev.agent_role ? <span className="ml-1 text-xs text-muted-foreground/70">({ev.agent_role})</span> : null}
              </td>
              <td className="max-w-0 truncate px-3 py-2" title={ev.session_id ?? undefined}>
                {ev.session_id ? (
                  <Link to={`/sessions/${encodeURIComponent(ev.session_id)}`} className="text-primary hover:underline">
                    {ev.session_id}
                  </Link>
                ) : <span className="text-muted-foreground" title="Direct API key call - no session">-</span>}
              </td>
              <td className="whitespace-nowrap px-3 py-2 text-right">
                {ev.prompt_tokens.toLocaleString()}/{ev.completion_tokens.toLocaleString()}
              </td>
              <td className="whitespace-nowrap px-3 py-2 text-right text-muted-foreground">
                {ev.cache_read_tokens > 0 || ev.cache_write_tokens > 0
                  ? `${ev.cache_read_tokens.toLocaleString()}/${ev.cache_write_tokens.toLocaleString()}`
                  : "-"}
              </td>
              <td className="whitespace-nowrap px-3 py-2 text-right">{ev.latency_ms.toLocaleString()}ms</td>
              <td className="whitespace-nowrap px-3 py-2 text-right">${ev.cost_usd.toFixed(6)}</td>
              <td className="whitespace-normal break-words px-3 py-2">
                {(() => {
                  const err = errorLabel(ev);
                  return err ? (
                    <Badge variant="destructive" className="font-mono text-[10px]" title={err.detail || undefined}>{err.label}</Badge>
                  ) : (
                    <Badge variant="outline" className="font-mono text-[10px] text-muted-foreground">ok</Badge>
                  );
                })()}
              </td>
            </tr>
          ))}
        </tbody>
      </table>
    </TableScroll>
  );
}

function ServedByTable({ rows }: { rows: UsageServedBy["served_by"] }) {
  return (
    <div className="h-full overflow-y-auto p-1">
      <Paged rows={rows}>{(pageRows) => (
      <table className="w-full text-xs">
        <thead>
          <tr className="border-b border-border/30 text-left font-mono text-[10px] uppercase tracking-wider text-muted-foreground">
            <th className="pb-1 font-normal">provider</th>
            <th className="pb-1 text-right font-normal">requests</th>
            <th className="pb-1 text-right font-normal">tokens</th>
            <th className="pb-1 text-right font-normal">avg ms</th>
            <th className="pb-1 text-right font-normal">via fb</th>
          </tr>
        </thead>
        <tbody className="font-mono text-[11px]">
          {pageRows.map((r) => (
            <tr key={r.provider} className="border-b border-border/10">
              <td className="py-1 text-foreground">{r.provider}</td>
              <td className="py-1 text-right text-muted-foreground">
                {r.requests.toLocaleString()}
              </td>
              <td className="py-1 text-right text-muted-foreground">
                {formatBigInt(r.tokens_total)}
              </td>
              <td className="py-1 text-right text-muted-foreground">
                {r.avg_latency_ms ?? "-"}
              </td>
              <td className="py-1 text-right text-muted-foreground">
                {r.via_failover > 0 ? r.via_failover : "-"}
              </td>
            </tr>
          ))}
        </tbody>
      </table>
      )}</Paged>
    </div>
  );
}

function TruncationStatsPanel({ data }: { data: UsageTruncationStats }) {
  const pct = (data.truncation_rate * 100).toFixed(2);
  return (
    <div className="flex h-full w-full flex-col gap-3 p-2">
      <div className="flex items-baseline gap-3">
        <span className="font-mono text-3xl font-semibold">
          {pct}%
        </span>
        <span className="text-xs text-muted-foreground">
          {data.truncated_requests.toLocaleString()} truncated · {data.total_blocks_dropped.toLocaleString()} blocks dropped
        </span>
      </div>
      {data.by_served_by.length > 0 ? (
        <div>
          <div className="mb-1 font-mono text-[10px] uppercase tracking-wider text-muted-foreground">
            most-truncated routes
          </div>
          <table className="w-full text-xs">
            <thead>
              <tr className="border-b border-border/30 text-left font-mono text-[10px] uppercase tracking-wider text-muted-foreground">
                <th className="pb-1 font-normal">served by</th>
                <th className="pb-1 text-right font-normal">trunc reqs</th>
                <th className="pb-1 text-right font-normal">total blocks</th>
              </tr>
            </thead>
            <tbody className="font-mono text-[11px]">
              {data.by_served_by.slice(0, 6).map((r) => (
                <tr key={r.provider} className="border-b border-border/10">
                  <td className="py-1 text-foreground">{r.provider}</td>
                  <td className="py-1 text-right text-muted-foreground">
                    {r.truncated_requests.toLocaleString()}
                  </td>
                  <td className="py-1 text-right text-muted-foreground">
                    {r.total_dropped.toLocaleString()}
                  </td>
                </tr>
              ))}
            </tbody>
          </table>
        </div>
      ) : (
        <div className="font-mono text-[10px] text-muted-foreground">
          no truncation events in window. either Mode 2 hasn't been needed, or
          truncate_enabled is off.
        </div>
      )}
    </div>
  );
}
