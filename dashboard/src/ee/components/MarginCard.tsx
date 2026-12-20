import { StatCard } from "@/components/admin/Primitives";
import type { UsageSummary } from "@/lib/api/types";
import { formatCostMTD } from "@/lib/spend";

/** What was billed on top of what the providers charged. */
export function MarginCard({ totals, period }: { totals: UsageSummary["totals"]; period: string }) {
  const margin = totals.margin_usd ?? 0;
  const cost = totals.upstream_cost_usd ?? 0;
  return (
    <StatCard
      label="Margin"
      value={`$${formatCostMTD(margin)}`}
      hint={cost > 0 ? `${((margin / cost) * 100).toFixed(1)}% on cost` : period}
      accent={margin < 0 ? "destructive" : "primary"}
    />
  );
}
