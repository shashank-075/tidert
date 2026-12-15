import { Activity, Heart } from 'lucide-react';
import { PageContainer, SectionHeader } from '@/components/admin/Primitives';
import { UserCell } from '@/components/admin/UserCell';
import { SpendOverview } from '@/components/admin/SpendOverview';
import { PeriodControl } from '@/components/admin/PeriodControl';
import { usePeriod } from '@/lib/period';
import { useUsageAnomalies } from '@/lib/api/usage';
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
import { Paged } from "@/components/admin/Paged";
import { TabbedCard, TabCount } from "@/components/admin/TabbedCard";
import { LiveNow, LiveStatus, ProviderKeys } from "@/components/admin/LiveNow";
import { useLiveDispatch } from "@/lib/api/live";

export default function Overview() {
  const control = usePeriod("30d");
  return (
    <PageContainer>
      <SectionHeader title="Overview" description="Spend, users and trend." action={<PeriodControl control={control} presets={["7d", "30d", "90d", "1y", "all"]} />} />
      <SpendOverview period={control.period} afterStats={<OperationsCard />} />
    </PageContainer>
  );
}

function OperationsCard() {
  const anomalies = useUsageAnomalies(14, 2.0, 20);
  const cap = useCostCap();
  const healthz = useHealthz();
  const readyz = useReadyz();
  const dispatch = useLiveDispatch();
  const healthy = !!healthz.data?.ok && !!readyz.data?.ok && (dispatch.data?.blocked_count ?? 0) === 0;
  const anomalyCount = anomalies.data?.anomalies.length ?? 0;
  const c = cap.data;
  const capState = !c ? undefined
    : !c.enforcement_on ? { text: "off", tone: "muted" as const }
      : c.would_block_next ? { text: "blocking", tone: "destructive" as const }
        : c.used_percent >= 80 ? { text: `${c.used_percent.toFixed(0)}%`, tone: "warning" as const }
          : { text: `${c.used_percent.toFixed(0)}%`, tone: "success" as const };
  return (
    <TabbedCard
      label="Operations"
      tabs={[
        {
          value: "live",
          label: "Live",
          badge: dispatch.data && dispatch.data.inflight > 0 ? <TabCount value={dispatch.data.inflight} tone="success" /> : undefined,
          action: <LiveStatus />,
          content: <LiveNow />,
        },
        {
          value: "anomalies",
          label: "Anomalies",
          badge: anomalies.data ? <TabCount value={anomalyCount} tone={anomalyCount > 0 ? "warning" : "muted"} /> : undefined,
          action: <span className="font-mono text-[11px] text-muted-foreground">yesterday vs 14 days</span>,
          content: <AnomaliesPanel />,
        },
        {
          value: "cap",
          label: "Spend cap",
          badge: capState ? <TabCount value={capState.text} tone={capState.tone} /> : undefined,
          content: <CostCapPanel />,
        },
        {
          value: "health",
          label: "Health",
          badge: <span className={`inline-flex h-2 w-2 rounded-full ${healthy ? "bg-success" : "bg-destructive"}`} aria-label={healthy ? "healthy" : "degraded"} />,
          content: (
            <div className="space-y-4">
              <InfraHealthPanel />
              <ProviderKeys />
            </div>
          ),
        },
      ]}
    />
  );
}


// ── Infra health panel (polls /healthz + /readyz every 5s) ─────────


function InfraHealthPanel() {
  const live = useHealthz();
  const ready = useReadyz();

  return (
    <div>

      <div className="grid grid-cols-1 gap-3 sm:grid-cols-2">
        <HealthCell label="/healthz" probe={live.data} icon={Heart} />
        <HealthCell label="/readyz" probe={ready.data} icon={Activity} />
      </div>
    </div>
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
      <div>
        <div className="font-mono text-xs text-muted-foreground">Loading cost cap…</div>
      </div>
    );
  }
  if (q.error || !q.data) {
    return (
      <div>
        <div className="font-mono text-xs text-destructive">
          Failed to load cost cap: {String((q.error as Error)?.message ?? "unknown")}
        </div>
      </div>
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



  return (
    <div>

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
    </div>
  );
}


// ── Anomalies panel ─────────────────────────────────────────────────


function AnomaliesPanel() {
  const a = useUsageAnomalies(14, 2.0, 20);

  return (
    <div>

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
    </div>
  );
}


// ── Live activity panel (last 60s, refreshes every 5s) ──────────────


