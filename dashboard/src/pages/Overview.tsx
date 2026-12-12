import { Link } from 'react-router-dom';
import { Activity, Database, Users as UsersIcon, AlertTriangle, Heart } from 'lucide-react';
import { PageContainer, SectionHeader } from '@/components/admin/Primitives';
import { SpendOverview } from '@/components/admin/SpendOverview';
import { UserCell } from '@/components/admin/UserCell';
import { useUserDirectory } from '@/lib/api/auth';
import { useUsageLive, useUsageAnomalies } from '@/lib/api/usage';
import { useHealthz, useReadyz } from '@/lib/api/health';
import { useCostCap, useUpdateCostCap, useDisableCostCap } from '@/lib/api/costcap';
import { useState } from 'react';
import { Button } from '@/components/ui/button';
import { Input } from '@/components/ui/input';
import { TableScroll } from '@/components/ui/table-scroll';
import {
  Select, SelectContent, SelectItem, SelectTrigger, SelectValue,
} from '@/components/ui/select';
import { toast } from 'sonner';
import { DollarSign } from 'lucide-react';
import { Paged } from "@/components/admin/Paged";

export default function Overview() {
  return (
    <PageContainer>
      <SectionHeader label="Overview" />

      <SpendOverview />

      <div className="mt-6">
        <LiveActivityPanel />
      </div>

      <div className="mt-6">
        <AnomaliesPanel />
      </div>

      <div className="mt-6">
        <CostCapPanel />
      </div>

      <div className="mt-6">
        <InfraHealthPanel />
      </div>
    </PageContainer>
  );
}


// ── Infra health panel (polls /healthz + /readyz every 5s) ─────────


function InfraHealthPanel() {
  const live = useHealthz();
  const ready = useReadyz();

  const liveOk = !!live.data?.ok;
  const readyOk = !!ready.data?.ok;
  const allGreen = liveOk && readyOk;

  return (
    <section className="surface rounded-lg p-5">
      <header className="mb-4 flex items-center justify-between">
        <div>
          <div className="font-mono text-[10px] uppercase tracking-[0.18em] text-muted-foreground">
            infra health
          </div>
          <h3 className="text-lg font-semibold tracking-tight">
            Gateway process
          </h3>
          <p className="mt-1 text-xs text-muted-foreground">
            Polls /healthz + /readyz every 5s. Reflects process liveness
            INDEPENDENTLY of the event-derived analytics below.
          </p>
        </div>
        <div className="flex items-center gap-2">
          <span className="relative flex h-2 w-2">
            <span
              className={`absolute inset-0 animate-ping rounded-full opacity-50 ${
                allGreen ? 'bg-success' : 'bg-destructive'
              }`}
            />
            <span
              className={`relative inline-flex h-2 w-2 rounded-full ${
                allGreen ? 'bg-success' : 'bg-destructive'
              }`}
            />
          </span>
          <span className="font-mono text-[10px] uppercase tracking-wider text-muted-foreground">
            {allGreen ? 'all green' : 'degraded'}
          </span>
        </div>
      </header>

      <div className="grid grid-cols-1 gap-3 sm:grid-cols-2">
        <HealthCell label="/healthz" probe={live.data} icon={Heart} />
        <HealthCell label="/readyz" probe={ready.data} icon={Activity} />
      </div>
    </section>
  );
}


function HealthCell({
  label,
  probe,
  icon: Icon,
}: {
  label: string;
  probe: { ok: boolean; status: number; latency_ms: number; detail?: unknown } | undefined;
  icon: React.ComponentType<{ className?: string }>;
}) {
  if (!probe) {
    return (
      <div className="rounded-md border border-border/30 bg-background/40 p-3">
        <div className="flex items-center gap-2">
          <Icon className="h-3 w-3 text-muted-foreground" />
          <span className="font-mono text-[10px] uppercase tracking-wider text-muted-foreground">
            {label}
          </span>
        </div>
        <div className="mt-1 font-mono text-base font-semibold text-muted-foreground">
          probing…
        </div>
      </div>
    );
  }
  const tone = probe.ok ? 'text-success' : 'text-destructive';
  return (
    <div className="rounded-md border border-border/30 bg-background/40 p-3">
      <div className="flex items-center gap-2">
        <Icon className={`h-3 w-3 ${tone}`} />
        <span className="font-mono text-[10px] uppercase tracking-wider text-muted-foreground">
          {label}
        </span>
      </div>
      <div className={`mt-1 font-mono text-base font-semibold ${tone}`}>
        {probe.ok ? `OK · ${probe.latency_ms}ms` : `${probe.status || 'ERR'} · ${probe.latency_ms}ms`}
      </div>
      {!probe.ok && typeof probe.detail === 'string' && (
        <div className="mt-1 truncate font-mono text-[10px] text-muted-foreground">
          {probe.detail}
        </div>
      )}
    </div>
  );
}


// ── Org-wide cost cap (global kill-switch on chat $) ─────────────────


function CostCapPanel() {
  const q = useCostCap();
  const update = useUpdateCostCap();
  const disable = useDisableCostCap();

  const [draftCap, setDraftCap] = useState<string>("");
  const [draftPeriod, setDraftPeriod] = useState<"daily" | "monthly">("monthly");

  if (q.isLoading) {
    return (
      <section className="surface rounded-lg p-5">
        <div className="font-mono text-xs text-muted-foreground">Loading cost cap…</div>
      </section>
    );
  }
  if (q.error || !q.data) {
    return (
      <section className="surface rounded-lg p-5">
        <div className="font-mono text-xs text-destructive">
          Failed to load cost cap: {String((q.error as Error)?.message ?? "unknown")}
        </div>
      </section>
    );
  }
  const s = q.data;

  const onSave = async () => {
    const n = parseFloat(draftCap);
    if (isNaN(n) || n < 0) {
      toast.error("cap_usd must be a non-negative number");
      return;
    }
    try {
      await update.mutateAsync({ cap_usd: n, period: draftPeriod });
      toast.success(`Cost cap set: $${n} / ${draftPeriod}`);
      setDraftCap("");
    } catch (exc) {
      toast.error(`Save failed: ${(exc as Error).message}`);
    }
  };

  const onDisable = async () => {
    if (!confirm("Disable the global cost cap? Chat traffic will run with no $ ceiling until you re-enable.")) return;
    try {
      await disable.mutateAsync();
      toast.success("Cost cap disabled");
    } catch (exc) {
      toast.error(`Disable failed: ${(exc as Error).message}`);
    }
  };

  const tone = !s.enforcement_on
    ? "border-border/40 bg-card/30"
    : s.would_block_next
      ? "border-destructive/60 bg-destructive/5"
      : s.used_percent >= 80
        ? "border-warning/60 bg-warning/5"
        : "border-success/40 bg-success/5";

  const statusLabel = !s.enforcement_on
    ? { label: "DISABLED", color: "text-muted-foreground" }
    : s.would_block_next
      ? { label: "BLOCKING", color: "text-destructive" }
      : s.used_percent >= 80
        ? { label: "NEAR CAP", color: "text-warning" }
        : { label: "ENFORCING", color: "text-success" };

  return (
    <section className={`rounded-lg border p-5 ${tone}`}>
      <header className="mb-3 flex items-end justify-between gap-4">
        <div>
          <div className="font-mono text-[10px] uppercase tracking-[0.18em] text-muted-foreground">
            org-wide spend ceiling
          </div>
          <h3 className="text-lg font-semibold tracking-tight">
            <DollarSign className="mr-1 inline h-4 w-4" />
            Global cost cap
          </h3>
          <p className="mt-1 text-xs text-muted-foreground">
            Hard 402 on every chat call once the running total reaches the cap.
            Refreshes every 10s.
          </p>
        </div>
        <span className={`font-mono text-xs font-semibold uppercase tracking-wider ${statusLabel.color}`}>
          {statusLabel.label}
        </span>
      </header>

      <div className="grid grid-cols-2 gap-3 sm:grid-cols-4">
        <div className="rounded-md border border-border/30 bg-background/40 p-3">
          <div className="font-mono text-[10px] uppercase tracking-wider text-muted-foreground">
            cap
          </div>
          <div className="mt-1 font-mono text-lg font-semibold tabular-nums">
            {s.enforcement_on ? `$${s.cap_usd.toFixed(2)}` : "—"}
          </div>
          <div className="mt-0.5 font-mono text-[10px] text-muted-foreground">
            per {s.period}
          </div>
        </div>
        <div className="rounded-md border border-border/30 bg-background/40 p-3">
          <div className="font-mono text-[10px] uppercase tracking-wider text-muted-foreground">
            spent
          </div>
          <div className="mt-1 font-mono text-lg font-semibold tabular-nums">
            ${s.spent_usd.toFixed(4)}
          </div>
          {s.enforcement_on && (
            <div className="mt-0.5 font-mono text-[10px] text-muted-foreground">
              {s.used_percent.toFixed(1)}% used
            </div>
          )}
        </div>
        <div className="rounded-md border border-border/30 bg-background/40 p-3">
          <div className="font-mono text-[10px] uppercase tracking-wider text-muted-foreground">
            period start
          </div>
          <div className="mt-1 font-mono text-sm font-semibold tabular-nums">
            {new Date(s.period_start).toLocaleString()}
          </div>
        </div>
        <div className="rounded-md border border-border/30 bg-background/40 p-3">
          <div className="font-mono text-[10px] uppercase tracking-wider text-muted-foreground">
            next request
          </div>
          <div className={`mt-1 font-mono text-sm font-semibold ${s.would_block_next ? "text-destructive" : "text-success"}`}>
            {s.would_block_next ? "WILL BE 402'd" : "WILL PASS"}
          </div>
        </div>
      </div>

      {s.enforcement_on && (
        <div className="mt-4 h-2 w-full overflow-hidden rounded-full bg-secondary">
          <div
            className={`h-full rounded-full transition-all ${
              s.would_block_next
                ? "bg-destructive"
                : s.used_percent >= 80
                  ? "bg-warning"
                  : "bg-success"
            }`}
            style={{ width: `${Math.min(100, s.used_percent)}%` }}
          />
        </div>
      )}

      <div className="mt-4 grid gap-3 sm:grid-cols-[1fr_140px_auto_auto]">
        <Input
          type="number"
          step="0.01"
          min={0}
          value={draftCap}
          onChange={(e) => setDraftCap(e.target.value)}
          placeholder={s.enforcement_on ? `$${s.cap_usd}` : "new cap (USD)"}
          className="font-mono text-sm"
        />
        <Select value={draftPeriod} onValueChange={(v) => setDraftPeriod(v as "daily" | "monthly")}>
          <SelectTrigger className="font-mono text-xs">
            <SelectValue />
          </SelectTrigger>
          <SelectContent>
            <SelectItem value="daily" className="text-xs">daily</SelectItem>
            <SelectItem value="monthly" className="text-xs">monthly</SelectItem>
          </SelectContent>
        </Select>
        <Button onClick={onSave} disabled={update.isPending || !draftCap} size="sm">
          {update.isPending ? "saving…" : "save"}
        </Button>
        <Button
          onClick={onDisable}
          disabled={disable.isPending || !s.enforcement_on}
          variant="outline"
          size="sm"
        >
          {disable.isPending ? "disabling…" : "disable"}
        </Button>
      </div>
    </section>
  );
}


// ── Anomalies panel ─────────────────────────────────────────────────


function AnomaliesPanel() {
  const a = useUsageAnomalies(14, 2.0, 20);

  return (
    <section className="surface rounded-lg p-5">
      <header className="mb-4 flex items-center justify-between">
        <div>
          <div className="font-mono text-[10px] uppercase tracking-[0.18em] text-muted-foreground">
            anomaly detection
          </div>
          <h3 className="text-lg font-semibold tracking-tight">
            Outliers (yesterday vs 14-day baseline, |z| ≥ 2)
          </h3>
          <p className="mt-1 text-xs text-muted-foreground">
            Spike: cost more than 2σ above mean. Idle: was active, dropped to 0.
          </p>
        </div>
      </header>

      {a.isLoading ? (
        <div className="font-mono text-xs text-muted-foreground">Loading...</div>
      ) : !a.data || a.data.anomalies.length === 0 ? (
        <div className="font-mono text-xs text-muted-foreground">
          No anomalies detected for {a.data?.yesterday_date ?? "yesterday"}.
        </div>
      ) : (
        <Paged rows={a.data.anomalies}>{(pageRows) => (
        <TableScroll surface={false}>
          <table className="w-full text-sm">
            <thead>
              <tr className="border-b border-border/30 text-left font-mono text-[10px] uppercase tracking-wider text-muted-foreground">
                <th className="pb-2 font-normal">user</th>
                <th className="pb-2 font-normal">kind</th>
                <th className="pb-2 text-right font-normal">z-score</th>
                <th className="pb-2 text-right font-normal">yesterday cost</th>
                <th className="pb-2 text-right font-normal">baseline mean</th>
                <th className="pb-2 text-right font-normal">yesterday reqs</th>
              </tr>
            </thead>
            <tbody className="font-mono text-xs">
              {pageRows.map((row) => (
                <tr key={row.user_id} className="border-b border-border/10 hover:bg-muted/20">
                  <td className="py-2">
                    <UserCell user_id={row.user_id} />
                  </td>
                  <td className="py-2">
                    <span
                      className={`inline-flex rounded px-1.5 py-0.5 font-mono text-[10px] ${
                        row.kind === "spike"
                          ? "bg-amber-500/20 text-amber-500"
                          : row.kind === "idle"
                            ? "bg-muted text-muted-foreground"
                            : "bg-blue-500/20 text-blue-500"
                      }`}
                    >
                      {row.kind}
                    </span>
                  </td>
                  <td className="py-2 text-right">{row.z_score?.toFixed(2) ?? "-"}</td>
                  <td className="py-2 text-right">${row.yesterday_cost_usd.toFixed(6)}</td>
                  <td className="py-2 text-right text-muted-foreground">
                    ${row.baseline_mean_cost_usd.toFixed(6)}
                  </td>
                  <td className="py-2 text-right">{row.yesterday_requests}</td>
                </tr>
              ))}
            </tbody>
          </table>
        </TableScroll>
        )}</Paged>
      )}
    </section>
  );
}


// ── Live activity panel (last 60s, refreshes every 5s) ──────────────


// Relative age from two server timestamps (never the client clock, so it is
// immune to viewer clock skew). "just now" under 5s, then s / m / h.
function formatAgo(nowIso: string, thenIso: string): string {
  const secs = Math.max(
    0,
    Math.round((Date.parse(nowIso) - Date.parse(thenIso)) / 1000),
  );
  if (!Number.isFinite(secs)) return "—";
  if (secs < 5) return "just now";
  if (secs < 60) return `${secs}s ago`;
  if (secs < 3600) return `${Math.floor(secs / 60)}m ago`;
  return `${Math.floor(secs / 3600)}h ago`;
}

function LiveActivityPanel() {
  const live = useUsageLive(60);
  // Single batch lookup; cached for 5min across the whole tree, no
  // per-row fetch, zero impact on the gateway hot path.
  const dir = useUserDirectory();
  const data = live.data;

  const userLabel = (id: string) => {
    const u = dir.data?.get(id);
    return u?.email || u?.display_name || `${id.slice(0, 8)}…`;
  };

  return (
    <section className="surface rounded-lg p-5">
      <header className="mb-4 flex items-center justify-between">
        <div>
          <div className="font-mono text-[10px] uppercase tracking-[0.18em] text-muted-foreground">
            real-time
          </div>
          <h3 className="text-lg font-semibold tracking-tight">
            Live activity
          </h3>
          <p className="mt-1 text-xs text-muted-foreground">
            Last 60 seconds, refreshes every 5s. Indexed read, zero hot-path cost.
          </p>
        </div>
        <div className="flex items-center gap-3">
          {data?.last_event_at && (
            <span className="font-mono text-[10px] uppercase tracking-wider text-muted-foreground">
              last activity {formatAgo(data.now, data.last_event_at)}
            </span>
          )}
          <div className="flex items-center gap-2">
            <span className="relative flex h-2 w-2">
              <span className="absolute inset-0 animate-ping rounded-full bg-primary opacity-50"></span>
              <span className="relative inline-flex h-2 w-2 rounded-full bg-primary"></span>
            </span>
            <span className="font-mono text-[10px] uppercase tracking-wider text-muted-foreground">
              live
            </span>
          </div>
        </div>
      </header>

      {live.isLoading && !data ? (
        <div className="font-mono text-xs text-muted-foreground">Loading...</div>
      ) : !data ? (
        <div className="font-mono text-xs text-destructive">
          Failed to load live data
        </div>
      ) : (
        <>
          <div className="grid grid-cols-2 gap-3 sm:grid-cols-3 md:grid-cols-6">
            <Stat label="rps" value={data.rps.toFixed(1)} icon={Activity} />
            <Stat label="active users" value={String(data.active_users)} icon={UsersIcon} />
            <Stat label="active sessions" value={String(data.active_sessions)} />
            <Stat label="cost (60s)" value={`$${data.cost_usd.toFixed(6)}`} />
            <Stat
              label="p50 / p95"
              value={`${data.p50_latency_ms ?? '-'}ms / ${data.p95_latency_ms ?? '-'}ms`}
            />
            <Stat
              label="cache · failover · errors"
              value={`${data.cache_hits} · ${data.failover_requests} · ${data.errors}`}
              accent={data.errors > 0 ? 'destructive' : undefined}
              icon={data.errors > 0 ? AlertTriangle : Database}
            />
          </div>

          <div className="mt-4 grid gap-4 lg:grid-cols-2">
            <Bars
              title="top served-by (now)"
              rows={data.top_served_by.map((s) => ({ label: s.provider, n: s.requests }))}
              empty="no traffic in window"
            />
            <Bars
              title="top users (now)"
              rows={data.top_users.map((u) => ({
                label: userLabel(u.user_id),
                n: u.requests,
                href: `/users/${encodeURIComponent(u.user_id)}`,
              }))}
              empty="no users active"
            />
          </div>
        </>
      )}
    </section>
  );
}


function Stat({
  label,
  value,
  icon: Icon,
  accent,
}: {
  label: string;
  value: string;
  icon?: React.ComponentType<{ className?: string }>;
  accent?: 'destructive';
}) {
  return (
    <div className="rounded-md border border-border/30 bg-background/40 p-3">
      <div className="flex items-center gap-2">
        {Icon && (
          <Icon
            className={`h-3 w-3 ${accent === 'destructive' ? 'text-destructive' : 'text-muted-foreground'}`}
          />
        )}
        <span className="font-mono text-[10px] uppercase tracking-wider text-muted-foreground">
          {label}
        </span>
      </div>
      <div
        className={`mt-1 font-mono text-base font-semibold ${
          accent === 'destructive' ? 'text-destructive' : ''
        }`}
      >
        {value}
      </div>
    </div>
  );
}


function Bars({
  title,
  rows,
  empty,
}: {
  title: string;
  rows: { label: string; n: number; href?: string }[];
  empty: string;
}) {
  if (!rows.length) {
    return (
      <div>
        <div className="mb-2 font-mono text-[10px] uppercase tracking-wider text-muted-foreground">
          {title}
        </div>
        <div className="font-mono text-[10px] text-muted-foreground">{empty}</div>
      </div>
    );
  }
  const max = Math.max(...rows.map((r) => r.n));
  return (
    <div>
      <div className="mb-2 font-mono text-[10px] uppercase tracking-wider text-muted-foreground">
        {title}
      </div>
      <div className="flex flex-col gap-1.5">
        {rows.map((r, i) => (
          <div key={`${r.label}-${i}`} className="flex items-center gap-2">
            {r.href ? (
              <Link
                to={r.href}
                className="w-28 truncate font-mono text-[11px] text-primary hover:underline"
              >
                {r.label}
              </Link>
            ) : (
              <span className="w-28 truncate font-mono text-[11px] text-foreground">
                {r.label}
              </span>
            )}
            <div className="relative h-2 flex-1 rounded bg-muted/40">
              <div
                className="absolute left-0 top-0 h-full rounded bg-primary"
                style={{ width: `${(r.n / max) * 100}%` }}
              />
            </div>
            <span className="w-10 text-right font-mono text-[10px] text-muted-foreground">
              {r.n}
            </span>
          </div>
        ))}
      </div>
    </div>
  );
}
