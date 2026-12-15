import { Bar, BarChart, CartesianGrid, ResponsiveContainer, Tooltip, XAxis, YAxis, type TooltipProps } from "recharts";
import type { TrendPoint } from "@/lib/api/traces";
import { cn } from "@/lib/utils";

function bucketLabel(ns: number, bucket: "hour" | "day") {
  const d = new Date(ns / 1e6);
  return bucket === "hour" ? d.toLocaleTimeString([], { hour: "2-digit", minute: "2-digit" }) : d.toLocaleDateString([], { month: "short", day: "numeric" });
}

function TrendTip({ active, payload, label }: TooltipProps<number, string>) {
  if (!active || !payload?.length) return null;
  const ok = Number(payload.find((p) => p.dataKey === "ok")?.value ?? 0);
  const failed = Number(payload.find((p) => p.dataKey === "failed")?.value ?? 0);
  return (
    <div className="rounded-lg border border-border bg-popover px-3 py-2 text-xs shadow-md">
      <div className="mb-1 font-medium">{label}</div>
      <div className="flex justify-between gap-6"><span className="text-muted-foreground">Calls</span><span className="tabular-nums">{(ok + failed).toLocaleString()}</span></div>
      {failed > 0 && <div className="flex justify-between gap-6"><span className="text-destructive">Failed</span><span className="tabular-nums text-destructive">{failed.toLocaleString()}</span></div>}
    </div>
  );
}

/**
 * Calls per hour or day, failures at the foot of each bar. Every bar stands on the axis, the grid is light and the
 * chart fills its box: give the box a height (or let it grow in a flex column).
 */
export function TrendChart({ points, bucket, className }: { points: TrendPoint[]; bucket: "hour" | "day"; className?: string }) {
  const data = points.map((p) => ({ at: bucketLabel(p.at_ns, bucket), failed: p.errors, ok: Math.max(p.calls - p.errors, 0) }));
  return (
    <div className={cn("min-h-[120px] w-full", className)}>
      <ResponsiveContainer width="100%" height="100%">
        <BarChart data={data} margin={{ top: 8, right: 4, bottom: 0, left: 0 }} barCategoryGap="22%">
          <CartesianGrid vertical={false} stroke="hsl(var(--border))" strokeDasharray="3 4" />
          <XAxis dataKey="at" tick={{ fontSize: 10, fill: "hsl(var(--muted-foreground))" }} tickLine={false} axisLine={{ stroke: "hsl(var(--border))" }} minTickGap={28} interval="preserveStartEnd" tickMargin={6} />
          <YAxis width={34} tick={{ fontSize: 10, fill: "hsl(var(--muted-foreground))" }} tickLine={false} axisLine={false} allowDecimals={false} tickCount={4} domain={[0, "auto"]} />
          <Tooltip cursor={{ fill: "hsl(var(--muted))", opacity: 0.35 }} content={<TrendTip />} />
          <Bar dataKey="failed" stackId="c" fill="hsl(var(--destructive))" maxBarSize={22} isAnimationActive={false} />
          <Bar dataKey="ok" stackId="c" fill="hsl(var(--primary))" maxBarSize={22} radius={[3, 3, 0, 0]} isAnimationActive={false} />
        </BarChart>
      </ResponsiveContainer>
    </div>
  );
}

/**
 * A row of small bars on a fine baseline: an empty period draws nothing, every bar stands on the baseline, and the
 * failed part sits at its foot.
 */
export function MiniBars({ points, className, tone = "primary", label }: { points: { total: number; failed?: number; title?: string }[]; className?: string; tone?: "primary" | "destructive" | "amber"; label?: string }) {
  const peak = Math.max(1, ...points.map((p) => p.total));
  const fill = tone === "destructive" ? "bg-destructive/80" : tone === "amber" ? "bg-amber-500/80" : "bg-primary/70";
  return (
    <span role={label ? "img" : undefined} aria-label={label} aria-hidden={label ? undefined : true} className={cn("relative inline-flex h-4 w-20 items-end gap-[2px] border-b border-border", className)}>
      {points.map((p, i) => (
        <span key={i} title={p.title} className="flex h-full flex-1 flex-col justify-end">
          {p.total > 0 && (
            <span className={cn("flex w-full flex-col justify-end overflow-hidden rounded-t-[1.5px]", fill)} style={{ height: `${Math.max((p.total / peak) * 100, 14)}%` }}>
              {!!p.failed && <span className="w-full bg-destructive" style={{ height: `${(p.failed / p.total) * 100}%` }} />}
            </span>
          )}
        </span>
      ))}
    </span>
  );
}
