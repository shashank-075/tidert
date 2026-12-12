import { useState } from "react";
import { useNavigate, useParams } from "react-router-dom";
import {
  ArrowLeft,
  Save,
  RefreshCw,
  RotateCcw,
} from "lucide-react";
import { PageContainer, SectionHeader } from "@/components/admin/Primitives";
import { Button } from "@/components/ui/button";
import { Input } from "@/components/ui/input";
import { Label } from "@/components/ui/label";
import { Badge } from "@/components/ui/badge";
import {
  Select,
  SelectContent,
  SelectItem,
  SelectTrigger,
  SelectValue,
} from "@/components/ui/select";
import { toast } from "@/components/ui/use-toast";
import { useAdminUser } from "@/lib/api/auth";
import {
  useUserQuota,
  useAssignUserPlan,
  useResetUserQuota,
  useCreditUserWallet,
} from "@/lib/api/users";
import { usePlans } from "@/lib/api/plans";
import { useUsageUserApps, useUsageForecast } from "@/lib/api/usage";
import { useUserQuotaState } from "@/lib/api/dashboard";
import { GatewayApiError } from "@/lib/api/client";
import { TableScroll } from "@/components/ui/table-scroll";
import { Link } from "react-router-dom";
import {
  Area, AreaChart, ResponsiveContainer, Tooltip as RechartsTooltip, XAxis, YAxis,
} from "recharts";
import { TrendingUp } from "lucide-react";
import { Paged } from "@/components/admin/Paged";

/**
 * Per-user admin view: who the gateway saw, and the user's plan, live
 * quota, wallet, burn rate, forecast and apps. The account itself lives at
 * the identity provider.
 */
export default function UserDetail() {
  const { userId = "" } = useParams<{ userId: string }>();
  const nav = useNavigate();
  const user = useAdminUser(userId);
  const quota = useUserQuota(userId);
  const u = user.data;

  return (
    <PageContainer>
      <div className="mb-4">
        <Button variant="ghost" size="sm" onClick={() => nav("/users")}>
          <ArrowLeft className="mr-1 h-4 w-4" /> all users
        </Button>
      </div>

      <SectionHeader
        title={u?.display_name || u?.email || userId}
        description={
          user.isLoading
            ? "loading…"
            : u
              ? `${u.email ?? "no email in their token"} · first seen ${new Date(u.first_seen_at).toLocaleString()} · last seen ${new Date(u.last_seen_at).toLocaleString()}`
              : "Not seen by the gateway yet: a plan or a wallet can still be set in advance."
        }
        action={
          <Badge variant="secondary" className="font-mono text-[10px]">
            {userId}
          </Badge>
        }
      />
      {user.error && <ErrorPanel title="gateway error" err={user.error} />}

      <div className="grid gap-6 lg:grid-cols-2">
        <QuotaSection
          userId={userId}
          quota={quota.data}
          loading={quota.isLoading}
          error={quota.error}
          refetch={quota.refetch}
        />
        <OverageSection
          userId={userId}
          quota={quota.data}
          loading={quota.isLoading}
        />
      </div>

      <div className="mt-6">
        <QuotaStateV2Section userId={userId} />
      </div>

      <div className="mt-6">
        <BurnRateAlert userId={userId} />
      </div>

      <div className="mt-6">
        <ForecastSection userId={userId} />
      </div>

      <div className="mt-6">
        <AppsConsumedSection userId={userId} />
      </div>
    </PageContainer>
  );
}

// ── Profile (display_name, phone, is_active, attributes) ────────────


// ── Roles ──────────────────────────────────────────────────────────


// ── Account features (plan tier, device quota, flags) ──────────────


// ── Gateway quota (plan, counters, reset) ───────────────────────────

function QuotaSection({
  userId,
  quota,
  loading,
  error,
  refetch,
}: {
  userId: string;
  quota: ReturnType<typeof useUserQuota>["data"];
  loading: boolean;
  error: unknown;
  refetch: () => void;
}) {
  const plans = usePlans();
  const assign = useAssignUserPlan(userId);
  const reset = useResetUserQuota();

  const onAssign = async (planId: string) => {
    try {
      await assign.mutateAsync({ plan_id: planId });
      toast({ title: "Plan assigned", description: planId });
    } catch (e) {
      toast({ title: "Assign failed", description: errMsg(e), variant: "destructive" });
    }
  };
  const onReset = async () => {
    if (!confirm(`Reset all counters + sticky block for ${userId}?`)) return;
    try {
      await reset.mutateAsync(userId);
      toast({ title: "Counters reset" });
      refetch();
    } catch (e) {
      toast({ title: "Reset failed", description: errMsg(e), variant: "destructive" });
    }
  };

  return (
    <Card
      title="Gateway quota"
      subtitle="plan · counters · sticky block"
      action={
        <Button variant="ghost" size="sm" onClick={refetch} className="h-7">
          <RefreshCw className="h-3 w-3" />
        </Button>
      }
    >
      {loading ? (
        <Loading />
      ) : error ? (
        <ErrorPanel err={error} />
      ) : !quota ? null : (
        <div className="space-y-3">
          <div className="flex items-center justify-between gap-2">
            <div>
              <Label className="font-mono text-[10px] uppercase tracking-wider">plan</Label>
              <div className="mt-1 font-mono text-xs">
                {quota.plan_id ?? <span className="italic text-muted-foreground">(default)</span>}
                {quota.has_override && (
                  <Badge variant="secondary" className="ml-2 font-mono text-[9px]">override</Badge>
                )}
              </div>
            </div>
            <Select
              value={quota.plan_id ?? undefined}
              onValueChange={onAssign}
              disabled={assign.isPending}
            >
              <SelectTrigger className="w-36 text-xs">
                <SelectValue placeholder="reassign" />
              </SelectTrigger>
              <SelectContent>
                {plans.data?.map((p) => (
                  <SelectItem key={p.id} value={p.id} className="font-mono text-xs">
                    {p.id}
                  </SelectItem>
                ))}
              </SelectContent>
            </Select>
          </div>

          {quota.usage.block_info && (
            <div className="rounded-md border border-warning/40 bg-warning/5 p-2.5">
              <div className="font-mono text-[10px] uppercase text-warning">sticky block</div>
              <div className="mt-1 grid grid-cols-2 gap-1 text-[11px]">
                <div>reason: {quota.usage.block_info.reason}</div>
                <div>metric: {quota.usage.block_info.metric}</div>
                <div>limit: {quota.usage.block_info.limit}</div>
                <div>actual: {quota.usage.block_info.actual}</div>
              </div>
            </div>
          )}

          <div className="rounded-md border border-border">
            <div className="border-b border-border px-2.5 py-1.5 font-mono text-[10px] uppercase text-muted-foreground">
              live counters · {quota.usage.counters.length}
            </div>
            {quota.usage.counters.length === 0 ? (
              <div className="p-3 text-center font-mono text-[11px] text-muted-foreground">no usage</div>
            ) : (
              <ul className="max-h-40 divide-y divide-border overflow-y-auto">
                {quota.usage.counters.map((c, i) => (
                  <li key={i} className="flex justify-between px-2.5 py-1 font-mono text-[11px]">
                    <span>{c.metric} · {c.window}</span>
                    <span className="tabular-nums">{c.value}</span>
                  </li>
                ))}
              </ul>
            )}
          </div>

          <Button
            variant="outline"
            onClick={onReset}
            disabled={reset.isPending}
            size="sm"
            className="w-full"
          >
            <RotateCcw className="mr-1 h-3 w-3" />
            {reset.isPending ? "resetting…" : "reset counters + block"}
          </Button>
          <p className="text-[10px] leading-snug text-muted-foreground">
            Zeroes this cycle's plan counters and lifts the sticky block. Gives the
            user their full plan allowance again immediately. Does NOT touch the
            overage wallet below.
          </p>
        </div>
      )}
    </Card>
  );
}

// ── Overage WALLET (USD cash on top of the plan) ────────────────────

/**
 * The user's USD overage wallet: cash consumed AFTER the plan limit is
 * reached (day / week / cycle — whichever binds first). Each request served
 * past the plan drains the wallet by its real cost. The balance PERSISTS
 * across billing cycles (a renewal zeroes the plan counters, never the
 * wallet) and only runs out when spent — then the user is plan-blocked again
 * and the cycle resumes cleanly. Crediting also lifts the sticky block, so
 * the user is unblocked on their very next request. The hot path stays at
 * zero SQL: the balance lives in the engine's RAM mirror.
 *
 * This is the same credit path a future self-service Stripe top-up will use.
 */
function fmtUSD(n: number): string {
  return `$${(n ?? 0).toLocaleString(undefined, { minimumFractionDigits: 2, maximumFractionDigits: 2 })}`;
}

function OverageSection({
  userId,
  quota,
  loading,
}: {
  userId: string;
  quota: ReturnType<typeof useUserQuota>["data"];
  loading: boolean;
}) {
  const credit = useCreditUserWallet(userId);
  const [amount, setAmount] = useState("");

  const balance = quota?.overage_balance_usd ?? 0;
  const granted = quota?.overage_granted_total_usd ?? 0;
  const consumed = Math.max(0, granted - balance);

  const submit = async (mode: "add" | "set") => {
    const n = parseFloat(amount);
    if (isNaN(n) || n < 0) {
      toast({ title: "Enter an amount in USD", variant: "destructive" });
      return;
    }
    try {
      const res = await credit.mutateAsync({ amount_usd: n, mode });
      setAmount("");
      toast({ title: `Wallet ${mode === "set" ? "set to" : "topped up →"} ${fmtUSD(res.balance_usd)}` });
    } catch (e) {
      toast({ title: "Top-up failed", description: errMsg(e), variant: "destructive" });
    }
  };

  if (loading && !quota) {
    return <Card title="Overage wallet" subtitle="cash on top of plan"><Loading /></Card>;
  }

  return (
    <Card title="Overage wallet" subtitle="USD cash on top of plan">
      <div className="space-y-3">
        <p className="text-[11px] text-muted-foreground leading-snug">
          Cash spent AFTER the plan limit (day / week / cycle). Drained by each
          request's real cost, persists across cycles until used up, then the
          cycle resumes cleanly. Hot path stays at zero SQL.
        </p>

        <div className="grid grid-cols-3 gap-2">
          <div className="rounded-md border border-border bg-muted/20 px-2 py-2">
            <div className="font-mono text-[10px] uppercase tracking-wider text-muted-foreground">remaining</div>
            <div className={`font-mono text-sm ${balance > 0 ? "text-emerald-500" : "text-muted-foreground"}`}>{fmtUSD(balance)}</div>
          </div>
          <div className="rounded-md border border-border bg-muted/20 px-2 py-2">
            <div className="font-mono text-[10px] uppercase tracking-wider text-muted-foreground">consumed</div>
            <div className="font-mono text-sm">{fmtUSD(consumed)}</div>
          </div>
          <div className="rounded-md border border-border bg-muted/20 px-2 py-2">
            <div className="font-mono text-[10px] uppercase tracking-wider text-muted-foreground">granted total</div>
            <div className="font-mono text-sm">{fmtUSD(granted)}</div>
          </div>
        </div>

        <div className="flex items-end gap-2">
          <div className="flex-1">
            <Label className="text-[10px] uppercase tracking-wider text-muted-foreground">amount (USD)</Label>
            <Input
              type="number"
              min={0}
              step="0.01"
              placeholder="e.g. 10.00"
              value={amount}
              onChange={(e) => setAmount(e.target.value)}
              className="h-8 px-2 font-mono text-xs"
            />
          </div>
          <Button onClick={() => submit("add")} disabled={credit.isPending} size="sm">
            <Save className="mr-1 h-3 w-3" />
            {credit.isPending ? "…" : "add cash"}
          </Button>
          <Button variant="outline" onClick={() => submit("set")} disabled={credit.isPending} size="sm">
            set
          </Button>
        </div>
      </div>
    </Card>
  );
}

// ── Danger zone (revoke sessions, delete) ───────────────────────────


// ── Generic UI helpers ──────────────────────────────────────────────

function Card({
  title,
  subtitle,
  children,
  action,
  className = "",
}: {
  title: string;
  subtitle?: string;
  children: React.ReactNode;
  action?: React.ReactNode;
  className?: string;
}) {
  return (
    <div className={`surface rounded-lg p-4 ${className}`}>
      <div className="mb-3 flex items-center justify-between">
        <div>
          <div className="font-mono text-[10px] uppercase tracking-wider text-muted-foreground">
            {title}
          </div>
          {subtitle && (
            <div className="text-[10px] text-muted-foreground/70">{subtitle}</div>
          )}
        </div>
        {action}
      </div>
      {children}
    </div>
  );
}

function Loading() {
  return <div className="py-4 text-center font-mono text-xs text-muted-foreground">loading…</div>;
}

function ErrorPanel({ err, title }: { err: unknown; title?: string }) {
  return (
    <div className="rounded-md border border-destructive/40 bg-destructive/5 p-3">
      {title && (
        <div className="mb-1 font-mono text-[10px] uppercase tracking-wider text-destructive">
          {title}
        </div>
      )}
      <pre className="whitespace-pre-wrap break-all font-mono text-[11px]">
        {errMsg(err)}
      </pre>
    </div>
  );
}

function errMsg(e: unknown): string {
  if (e instanceof GatewayApiError) {
    if (typeof e.detail === "string") return `${e.status}: ${e.detail}`;
    return `${e.status}: ${JSON.stringify(e.detail)}`;
  }
  if (e instanceof Error) return e.message;
  return String(e);
}


// ── Quota state v2 (denormalised view: plan_name + blocked_until) ───
//
// Distinct from QuotaSection above which reads
// /admin/quota/users/{id} (the legacy authoritative shape used for
// CRUD). This panel reads /admin/users/{id}/quota-state, the v2 denorm
// view that joins plan_name in and exposes blocked_until as a precise
// timestamp so the dashboard can render a real countdown until the
// sticky block lifts. Polls every 30s.

function QuotaStateV2Section({ userId }: { userId: string }) {
  const q = useUserQuotaState(userId);

  if (q.isLoading) return null;
  if (q.error || !q.data) return null;

  const s = q.data;
  const blockedAt = s.blocked_until ? new Date(s.blocked_until) : null;
  const isBlocked = blockedAt !== null && blockedAt.getTime() > Date.now();
  const secondsRemaining = isBlocked
    ? Math.max(0, Math.floor((blockedAt!.getTime() - Date.now()) / 1000))
    : 0;

  const accent = isBlocked
    ? "border-destructive/60 bg-destructive/5"
    : "border-border/40 bg-card/30";

  return (
    <section className={`rounded-lg border p-5 ${accent}`}>
      <header className="mb-3 flex items-end justify-between gap-4">
        <div>
          <div className="font-mono text-[10px] uppercase tracking-[0.18em] text-muted-foreground">
            quota state · v2
          </div>
          <h3 className="text-lg font-semibold tracking-tight">
            {isBlocked ? "Sticky block active" : "Quota healthy"}
          </h3>
          <p className="mt-1 text-xs text-muted-foreground">
            Denormalised view (plan_name + blocked_until). Refreshes every 30s.
          </p>
        </div>
        <span
          className={`font-mono text-xs font-semibold uppercase tracking-wider ${
            isBlocked ? "text-destructive" : "text-success"
          }`}
        >
          {isBlocked ? "BLOCKED" : "OK"}
        </span>
      </header>

      <div className="grid grid-cols-2 gap-3 sm:grid-cols-4">
        <div className="rounded-md border border-border/30 bg-background/40 p-3">
          <div className="font-mono text-[10px] uppercase tracking-wider text-muted-foreground">
            plan name
          </div>
          <div className="mt-1 font-mono text-sm font-semibold">
            {s.plan_name ?? s.plan_id ?? <span className="italic text-muted-foreground">(default)</span>}
          </div>
        </div>
        <div className="rounded-md border border-border/30 bg-background/40 p-3">
          <div className="font-mono text-[10px] uppercase tracking-wider text-muted-foreground">
            blocked until
          </div>
          <div className={`mt-1 font-mono text-sm font-semibold ${isBlocked ? "text-destructive" : ""}`}>
            {blockedAt ? blockedAt.toLocaleString() : "—"}
          </div>
        </div>
        <div className="rounded-md border border-border/30 bg-background/40 p-3">
          <div className="font-mono text-[10px] uppercase tracking-wider text-muted-foreground">
            block reason
          </div>
          <div className="mt-1 font-mono text-sm font-semibold">
            {s.block_reason ?? "—"}
          </div>
        </div>
        <div className="rounded-md border border-border/30 bg-background/40 p-3">
          <div className="font-mono text-[10px] uppercase tracking-wider text-muted-foreground">
            unblock in
          </div>
          <div className={`mt-1 font-mono text-sm font-semibold ${isBlocked ? "text-warning" : ""}`}>
            {isBlocked ? formatDuration(secondsRemaining) : "—"}
          </div>
          {isBlocked && s.block_metric && (
            <div className="mt-0.5 font-mono text-[10px] text-muted-foreground">
              metric: {s.block_metric}
            </div>
          )}
        </div>
      </div>
    </section>
  );
}

function formatDuration(seconds: number): string {
  if (seconds <= 0) return "0s";
  const days = Math.floor(seconds / 86400);
  const hours = Math.floor((seconds % 86400) / 3600);
  const minutes = Math.floor((seconds % 3600) / 60);
  const secs = seconds % 60;
  if (days > 0) return `${days}d ${hours}h`;
  if (hours > 0) return `${hours}h ${minutes}m`;
  if (minutes > 0) return `${minutes}m ${secs}s`;
  return `${secs}s`;
}


// ── Burn-rate alert (predicts when the user hits their monthly cap) ──
//
// Pure client-side projection over data already on the page:
//   - useUserQuota(userId)          → effective_limits.cost_usd.per_month.limit
//   - useUsageForecast(userId, 7)   → daily_avg_cost_usd + month_to_date
//
// Both hooks are mounted elsewhere on the page (QuotaSection +
// ForecastSection) so TanStack Query dedupes — zero extra round-trips.
// Formula:
//   remaining_budget = limit - mtd
//   days_to_limit    = remaining_budget / daily_avg
// Verdict:
//   days_to_limit <= 0                              → already over
//   days_to_limit <  days_remaining_in_month        → will exceed
//   days_to_limit >= days_remaining_in_month        → safe

function BurnRateAlert({ userId }: { userId: string }) {
  const quota = useUserQuota(userId);
  const forecast = useUsageForecast(userId, 7);

  if (quota.isLoading || forecast.isLoading) return null;
  if (!quota.data || !forecast.data) return null;

  const limits = quota.data.effective_limits;
  const monthlyLimit = limits?.cost_usd?.per_month?.limit ?? null;

  // Nothing to project against → don't render. We don't want to clutter
  // the page for users on unlimited / token-only plans.
  if (!monthlyLimit || monthlyLimit <= 0) return null;

  const dailyAvg = forecast.data.daily_avg_cost_usd ?? 0;
  const mtd = forecast.data.month_to_date_cost_usd ?? 0;
  const daysRemainingInMonth = forecast.data.days_remaining_in_month ?? 0;
  const remainingBudget = Math.max(0, monthlyLimit - mtd);
  const usedPct = monthlyLimit > 0 ? Math.min(100, (mtd / monthlyLimit) * 100) : 0;

  // daily_avg = 0 → no usage in lookback → we can't project
  const daysToLimit = dailyAvg > 0 ? remainingBudget / dailyAvg : Infinity;
  const willExceed = Number.isFinite(daysToLimit) && daysToLimit < daysRemainingInMonth;
  const alreadyOver = mtd >= monthlyLimit;

  const accent = alreadyOver
    ? "border-destructive/60 bg-destructive/5"
    : willExceed
      ? "border-warning/60 bg-warning/5"
      : "border-success/40 bg-success/5";

  const status = alreadyOver
    ? { label: "OVER BUDGET", color: "text-destructive" }
    : willExceed
      ? { label: "WILL EXCEED", color: "text-warning" }
      : { label: "ON TRACK", color: "text-success" };

  return (
    <section className={`rounded-lg border p-5 ${accent}`}>
      <header className="mb-3 flex items-end justify-between gap-4">
        <div>
          <div className="font-mono text-[10px] uppercase tracking-[0.18em] text-muted-foreground">
            burn rate
          </div>
          <h3 className="text-lg font-semibold tracking-tight">
            Budget projection
          </h3>
          <p className="mt-1 text-xs text-muted-foreground">
            Linear extrapolation of the last 7-day burn rate against this
            user's monthly cost cap.
          </p>
        </div>
        <span className={`font-mono text-xs font-semibold uppercase tracking-wider ${status.color}`}>
          {status.label}
        </span>
      </header>

      <div className="grid grid-cols-2 gap-3 sm:grid-cols-4">
        <BurnStat
          label="monthly cap"
          value={`$${formatBudget(monthlyLimit)}`}
        />
        <BurnStat
          label="spent · mtd"
          value={`$${formatBudget(mtd)}`}
          hint={`${usedPct.toFixed(1)}% used`}
        />
        <BurnStat
          label="remaining"
          value={`$${formatBudget(remainingBudget)}`}
        />
        <BurnStat
          label="time to limit"
          value={
            !Number.isFinite(daysToLimit)
              ? "—"
              : alreadyOver
                ? "now"
                : `${daysToLimit.toFixed(1)}d`
          }
          hint={
            !Number.isFinite(daysToLimit)
              ? "no usage in last 7d"
              : `${daysRemainingInMonth}d left in month`
          }
          highlight={willExceed || alreadyOver}
        />
      </div>

      <div className="mt-4 h-2 w-full overflow-hidden rounded-full bg-secondary">
        <div
          className={`h-full rounded-full transition-all ${
            alreadyOver
              ? "bg-destructive"
              : willExceed
                ? "bg-warning"
                : "bg-success"
          }`}
          style={{ width: `${usedPct}%` }}
        />
      </div>

      {(willExceed || alreadyOver) && (
        <div className="mt-3 text-xs text-muted-foreground">
          At the current burn rate of{" "}
          <span className="font-mono text-foreground">
            ${formatBudget(dailyAvg)}/day
          </span>
          , this user will{" "}
          {alreadyOver ? (
            <>have <span className="font-mono text-destructive">already</span> exceeded</>
          ) : (
            <>
              hit the cap in{" "}
              <span className="font-mono text-warning">
                {daysToLimit.toFixed(1)} day{daysToLimit === 1 ? "" : "s"}
              </span>
              , leaving{" "}
              <span className="font-mono">
                {Math.max(0, daysRemainingInMonth - daysToLimit).toFixed(1)} day
                {Math.abs(daysRemainingInMonth - daysToLimit - 1) < 1e-9 ? "" : "s"}
              </span>{" "}
              of cliff before EoM
            </>
          )}
          .
        </div>
      )}
    </section>
  );
}

function BurnStat({
  label,
  value,
  hint,
  highlight,
}: {
  label: string;
  value: string;
  hint?: string;
  highlight?: boolean;
}) {
  return (
    <div>
      <div className="font-mono text-[10px] uppercase tracking-wider text-muted-foreground">
        {label}
      </div>
      <div
        className={`mt-1 font-mono text-lg font-semibold tabular-nums ${
          highlight ? "text-warning" : "text-foreground"
        }`}
      >
        {value}
      </div>
      {hint && (
        <div className="mt-0.5 font-mono text-[10px] text-muted-foreground">
          {hint}
        </div>
      )}
    </div>
  );
}

function formatBudget(n: number): string {
  if (n >= 100) return n.toFixed(2);
  if (n >= 1) return n.toFixed(4);
  return n.toFixed(6);
}


// ── Cost forecast for this user ──────────────────────────────────────


function ForecastSection({ userId }: { userId: string }) {
  const [lookback, setLookback] = useState<number>(7);
  const f = useUsageForecast(userId, lookback);

  return (
    <section className="rounded-lg border border-border/40 bg-card/30 p-5">
      <header className="mb-4 flex items-end justify-between gap-4">
        <div>
          <div className="font-mono text-[10px] uppercase tracking-[0.18em] text-muted-foreground">
            forecast
          </div>
          <h3 className="text-lg font-semibold tracking-tight">
            <TrendingUp className="mr-1 inline h-4 w-4" />
            Cost projection
          </h3>
          <p className="mt-1 text-xs text-muted-foreground">
            Linear burn rate based on the last {lookback} days. Helps anticipate
            quota exhaustion before it happens.
          </p>
        </div>
        <Select
          value={String(lookback)}
          onValueChange={(v) => setLookback(Number(v))}
        >
          <SelectTrigger className="h-8 w-32 font-mono text-xs">
            <SelectValue />
          </SelectTrigger>
          <SelectContent>
            <SelectItem value="3">3-day rate</SelectItem>
            <SelectItem value="7">7-day rate</SelectItem>
            <SelectItem value="14">14-day rate</SelectItem>
            <SelectItem value="30">30-day rate</SelectItem>
          </SelectContent>
        </Select>
      </header>

      {f.isLoading ? (
        <div className="font-mono text-xs text-muted-foreground">Loading...</div>
      ) : f.error ? (
        <div className="font-mono text-xs text-destructive">
          Failed to load forecast
        </div>
      ) : !f.data ? (
        <div className="font-mono text-xs text-muted-foreground">No data</div>
      ) : (
        <>
          <div className="grid grid-cols-2 gap-3 sm:grid-cols-4">
            <ForecastStat
              label="daily avg cost"
              value={`$${(f.data.daily_avg_cost_usd ?? 0).toFixed(6)}`}
            />
            <ForecastStat
              label="month-to-date"
              value={`$${(f.data.month_to_date_cost_usd ?? 0).toFixed(6)}`}
            />
            <ForecastStat
              label="projected end-of-month"
              value={`$${(f.data.projected_eom_cost_usd ?? 0).toFixed(6)}`}
              highlight
            />
            <ForecastStat
              label="days remaining"
              value={String(f.data.days_remaining_in_month ?? 0)}
            />
          </div>

          {f.data.series.length > 0 && (
            <div className="mt-4 h-40">
              <ResponsiveContainer width="100%" height="100%">
                <AreaChart data={f.data.series}>
                  <defs>
                    <linearGradient id="forecastCost" x1="0" y1="0" x2="0" y2="1">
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
                  <RechartsTooltip
                    labelFormatter={(v) => `${v}`}
                    formatter={(v: number) => [`$${v.toFixed(6)}`, "cost"]}
                    contentStyle={{ backgroundColor: "hsl(var(--popover))", border: "1px solid hsl(var(--border))", fontSize: 11, fontFamily: "monospace" }}
                  />
                  <Area
                    type="monotone"
                    dataKey="cost_usd"
                    stroke="hsl(var(--primary))"
                    fill="url(#forecastCost)"
                    strokeWidth={2}
                  />
                </AreaChart>
              </ResponsiveContainer>
            </div>
          )}

          <div className="mt-3 font-mono text-[10px] text-muted-foreground">
            Daily avg: {f.data.daily_avg_requests} requests, {f.data.daily_avg_tokens.toLocaleString()} tokens
          </div>
        </>
      )}
    </section>
  );
}

function ForecastStat({
  label,
  value,
  highlight,
}: {
  label: string;
  value: string;
  highlight?: boolean;
}) {
  return (
    <div className="rounded-md border border-border/30 bg-background/40 p-3">
      <div className="font-mono text-[10px] uppercase tracking-wider text-muted-foreground">
        {label}
      </div>
      <div className={`mt-1 font-mono text-lg font-semibold ${highlight ? "text-primary" : ""}`}>
        {value}
      </div>
    </div>
  );
}


// ── Apps consumed by this user ───────────────────────────────────────


function AppsConsumedSection({ userId }: { userId: string }) {
  const [days, setDays] = useState<number>(30);
  const apps = useUsageUserApps(userId, days, 50);

  return (
    <section className="rounded-lg border border-border/40 bg-card/30 p-5">
      <header className="mb-4 flex items-end justify-between gap-4">
        <div>
          <div className="font-mono text-[10px] uppercase tracking-[0.18em] text-muted-foreground">
            attribution
          </div>
          <h3 className="text-lg font-semibold tracking-tight">Apps consumed</h3>
          <p className="mt-1 text-xs text-muted-foreground">
            Where this user's budget went over the window. Click an app to drill down.
          </p>
        </div>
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
      </header>

      {apps.isLoading ? (
        <div className="font-mono text-xs text-muted-foreground">Loading...</div>
      ) : apps.error ? (
        <div className="font-mono text-xs text-destructive">
          Failed to load apps usage.
        </div>
      ) : apps.data?.apps?.length ? (
        <Paged rows={apps.data.apps}>{(pageRows) => (
        <TableScroll surface={false}>
          <table className="w-full text-base">
            <thead>
              <tr className="border-b border-border/30 text-left font-mono text-xs uppercase tracking-wider text-muted-foreground">
                <th className="pb-3 font-normal">app</th>
                <th className="pb-3 text-right font-normal">requests</th>
                <th className="pb-3 text-right font-normal">tokens</th>
                <th className="pb-3 text-right font-normal">cost</th>
                <th className="pb-3 text-right font-normal">sessions</th>
                <th className="pb-3 text-right font-normal">agents</th>
                <th className="pb-3 text-right font-normal">last seen</th>
              </tr>
            </thead>
            <tbody className="font-mono text-sm">
              {pageRows.map((a) => (
                <tr key={a.app_id} className="border-b border-border/10 hover:bg-muted/20">
                  <td className="py-2">
                    <Link
                      to={`/apps/${encodeURIComponent(a.app_id)}?user_id=${encodeURIComponent(userId)}`}
                      className="text-primary hover:underline"
                    >
                      {a.app_id}
                    </Link>
                  </td>
                  <td className="py-2 text-right">{(a.requests ?? 0).toLocaleString()}</td>
                  <td className="py-2 text-right">{(a.tokens_total ?? 0).toLocaleString()}</td>
                  <td className="py-2 text-right">${(a.cost_usd ?? 0).toFixed(6)}</td>
                  <td className="py-2 text-right">{a.sessions ?? 0}</td>
                  <td className="py-2 text-right">{a.agents ?? 0}</td>
                  <td className="py-2 text-right text-muted-foreground">
                    {a.last_seen_at ? new Date(a.last_seen_at).toLocaleString() : "-"}
                  </td>
                </tr>
              ))}
            </tbody>
          </table>
        </TableScroll>
        )}</Paged>
      ) : (
        <div className="font-mono text-xs text-muted-foreground">
          No app activity in the last {days} day{days !== 1 ? "s" : ""}.
        </div>
      )}
    </section>
  );
}
