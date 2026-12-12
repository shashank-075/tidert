import { useMemo, useState } from "react";
import { Grid3x3, Info } from "lucide-react";
import { PageContainer, SectionHeader } from "@/components/admin/Primitives";
import { Badge } from "@/components/ui/badge";
import { TableScroll } from "@/components/ui/table-scroll";
import {
  Select, SelectContent, SelectItem, SelectTrigger, SelectValue,
} from "@/components/ui/select";
import { SearchPicker } from "@/components/admin/SearchPicker";
import { PERIODS, periodLabel } from "@/components/admin/PeriodPicker";
import { useUsagePivot, useUsageByApp } from "@/lib/api/usage";
import { useUserDirectory } from "@/lib/api/auth";
import { Paged } from "@/components/admin/Paged";

const DIMS = [
  "user_id", "app_id", "agent_id", "model", "provider", "served_by",
  "day", "hour", "week", "month",
];

// Human labels for the raw dimension keys the pivot API speaks - "user_id"
// is a column name, not something anyone should have to read as-is.
const DIM_LABELS: Record<string, string> = {
  user_id: "User",
  app_id: "App",
  agent_id: "Agent",
  model: "Model",
  provider: "Provider",
  served_by: "Served by",
  day: "Day",
  hour: "Hour",
  week: "Week",
  month: "Month",
};
const dimLabel = (d: string) => DIM_LABELS[d] ?? d;
const VALUES = [
  "requests", "tokens_total", "tokens_input", "tokens_output",
  "cost_usd", "avg_latency_ms", "errors", "cache_hits", "failovers",
];

const DEFAULT_PRESETS: { label: string; row: string; col: string; value: string }[] = [
  { label: "Cost: users × apps", row: "user_id", col: "app_id", value: "cost_usd" },
  { label: "Requests: app × day", row: "app_id", col: "day", value: "requests" },
  { label: "Tokens: provider × model", row: "provider", col: "model", value: "tokens_total" },
  { label: "Errors: provider × day", row: "provider", col: "day", value: "errors" },
  { label: "Cache hits: served-by × app", row: "served_by", col: "app_id", value: "cache_hits" },
  { label: "Failovers: app × served-by", row: "app_id", col: "served_by", value: "failovers" },
];

/**
 * Dynamic pivot table over gateway_usage_events. Pick row dimension,
 * column dimension, value to aggregate, time window. Backend
 * whitelists every choice; SQL is parameter-bound. Cap is
 * max_rows × max_cols cells.
 */
export default function Pivot() {
  const [row, setRow] = useState<string>("user_id");
  const [col, setCol] = useState<string>("app_id");
  const [value, setValue] = useState<string>("cost_usd");
  const [days, setDays] = useState<number>(30);
  const [userId, setUserId] = useState<string>("");
  const [appId, setAppId] = useState<string>("");

  const userDir = useUserDirectory();
  const appDirectory = useUsageByApp(365, 200);
  const userOptions = Array.from(userDir.data?.entries() ?? []).map(([id, u]) => ({
    value: id,
    label: u.email || u.display_name || id,
  }));
  const appOptions = (appDirectory.data?.apps ?? []).map((a) => ({ value: a.app_id, label: a.app_id }));

  // user_id/app_id are opaque UUIDs nobody can recognize by eye - resolve
  // to the same human label everywhere a raw key from that dimension
  // would otherwise be shown (row/col headers, titles, totals).
  const resolveKey = (dim: string, key: string): string => {
    if (dim === "user_id") return userDir.data?.get(key)?.email || userDir.data?.get(key)?.display_name || key;
    return key;
  };

  const q = useUsagePivot({
    row, col, value, days,
    maxRows: 30, maxCols: 30,
    userId: userId || undefined,
    appId: appId || undefined,
  });

  // Build a Map for O(1) cell lookup
  const cellMap = useMemo(() => {
    const m = new Map<string, number>();
    for (const c of q.data?.cells ?? []) {
      m.set(`${c.row}\x1f${c.col}`, c.value);
    }
    return m;
  }, [q.data]);

  const fmt = (v: number) => {
    if (value === "cost_usd") return `$${v.toFixed(6)}`;
    if (value === "avg_latency_ms") return `${Math.round(v)}ms`;
    if (v >= 1e6) return `${(v / 1e6).toFixed(1)}M`;
    if (v >= 1e3) return `${(v / 1e3).toFixed(1)}k`;
    return Math.round(v).toLocaleString();
  };

  // Heatmap intensity (color scale from light to strong primary)
  const maxCell = useMemo(() => {
    let m = 0;
    for (const c of q.data?.cells ?? []) if (c.value > m) m = c.value;
    return m;
  }, [q.data]);

  const cellBg = (v: number) => {
    if (!maxCell || v === 0) return "transparent";
    const intensity = Math.min(1, v / maxCell);
    const opacity = (0.05 + intensity * 0.45).toFixed(3);
    return `hsl(var(--primary) / ${opacity})`;
  };

  return (
    <PageContainer className="max-w-[1600px]">
      <SectionHeader
        title="Pivot table"
        description="Cross any two dimensions."
      />

      {/* Presets */}
      <div className="mb-4 flex flex-wrap gap-2">
        {DEFAULT_PRESETS.map((p) => (
          <button
            key={p.label}
            onClick={() => { setRow(p.row); setCol(p.col); setValue(p.value); }}
            className={`rounded-full border px-3 py-1 font-mono text-xs transition-colors ${
              row === p.row && col === p.col && value === p.value
                ? "border-primary bg-primary/10 text-primary"
                : "border-border/40 hover:border-border-strong hover:bg-muted/40"
            }`}
          >
            {p.label}
          </button>
        ))}
      </div>

      {/* Controls */}
      <div className="mb-4 grid grid-cols-2 gap-3 md:grid-cols-6">
        <ControlSelect label="row" value={row} onChange={setRow} options={DIMS.filter((d) => d !== col)} renderOption={dimLabel} />
        <ControlSelect label="column" value={col} onChange={setCol} options={DIMS.filter((d) => d !== row)} renderOption={dimLabel} />
        <ControlSelect label="value" value={value} onChange={setValue} options={VALUES} />
        <ControlSelect
          label="window"
          value={String(days)}
          onChange={(v) => setDays(Number(v))}
          options={PERIODS.map((p) => String(p.days))}
          renderOption={(v) => periodLabel(Number(v))}
        />
        <SearchPicker
          label="user filter"
          placeholder="Any user"
          options={userOptions}
          value={userId}
          onSelect={setUserId}
        />
        <SearchPicker
          label="app filter"
          placeholder="Any app"
          options={appOptions}
          value={appId}
          onSelect={setAppId}
        />
      </div>

      {/* Stats bar */}
      {q.data && (
        <div className="mb-4 flex flex-wrap items-center gap-4 rounded-md border border-border/30 bg-card/30 px-4 py-2 font-mono text-sm">
          <span className="font-mono text-xs uppercase tracking-wider text-muted-foreground">
            <Grid3x3 className="mr-1 inline h-3 w-3" />
            {q.data.row_keys.length} × {q.data.col_keys.length}
          </span>
          <span>
            <span className="text-muted-foreground">grand total:</span>{" "}
            <span className="font-semibold">{fmt(q.data.grand_total)}</span>
          </span>
          {q.data.truncated && (
            <Badge variant="secondary" className="gap-1 font-mono text-xs">
              <Info className="h-3 w-3" />
              truncated to top 30 × 30
            </Badge>
          )}
        </div>
      )}

      {/* Pivot table */}
      {q.isLoading ? (
        <div className="space-y-2">
          {Array.from({ length: 8 }).map((_, i) => (
            <div key={i} className="h-8 animate-pulse rounded bg-muted/40" />
          ))}
        </div>
      ) : q.error ? (
        <div className="rounded-md border border-destructive/40 bg-destructive/10 p-4 font-mono text-sm text-destructive">
          {(q.error as Error).message || "Failed to load pivot"}
        </div>
      ) : !q.data || q.data.row_keys.length === 0 ? (
        <div className="rounded-md border border-border/30 bg-card/20 p-6 text-center font-mono text-sm text-muted-foreground">
          No data for this dimension combination in the last {days} days.
        </div>
      ) : (
        <TableScroll
          surface={false}
          className="rounded-lg border border-border/40 bg-card/30"
        >
          <Paged rows={q.data.row_keys}>{(pageRows) => (
          <table className="min-w-full text-sm">
            <thead className="sticky top-0 z-10 bg-card">
              <tr className="border-b border-border/30 text-left font-mono text-xs uppercase tracking-wider text-muted-foreground">
                <th className="sticky left-0 z-20 bg-card px-3 py-3 font-semibold">
                  {dimLabel(q.data.row)} ↓ / {dimLabel(q.data.col)} →
                </th>
                {q.data.col_keys.map((ck) => (
                  <th
                    key={ck}
                    className="whitespace-nowrap px-3 py-3 text-right font-normal"
                    title={`${resolveKey(q.data!.col, ck)} · total ${fmt(q.data.col_totals[ck] ?? 0)}`}
                  >
                    {resolveKey(q.data!.col, ck)}
                  </th>
                ))}
                <th className="sticky right-0 z-20 bg-card px-3 py-3 text-right font-semibold">
                  total
                </th>
              </tr>
            </thead>
            <tbody className="font-mono text-sm">
              {pageRows.map((rk) => (
                <tr key={rk} className="border-b border-border/10 hover:bg-muted/10">
                  <td
                    className="sticky left-0 z-10 whitespace-nowrap bg-card px-3 py-2 font-medium"
                    title={resolveKey(q.data!.row, rk)}
                  >
                    {resolveKey(q.data!.row, rk)}
                  </td>
                  {q.data!.col_keys.map((ck) => {
                    const v = cellMap.get(`${rk}\x1f${ck}`) || 0;
                    return (
                      <td
                        key={ck}
                        className="px-3 py-2 text-right tabular-nums"
                        style={{ backgroundColor: cellBg(v) }}
                      >
                        {v > 0 ? fmt(v) : <span className="text-muted-foreground/40">·</span>}
                      </td>
                    );
                  })}
                  <td className="sticky right-0 z-10 bg-card px-3 py-2 text-right font-semibold tabular-nums">
                    {fmt(q.data.row_totals[rk] ?? 0)}
                  </td>
                </tr>
              ))}
              {/* Column totals row */}
              <tr className="border-t-2 border-border/40 bg-muted/20 font-semibold">
                <td className="sticky left-0 z-10 bg-muted/20 px-3 py-2">total</td>
                {q.data.col_keys.map((ck) => (
                  <td key={ck} className="px-3 py-2 text-right tabular-nums">
                    {fmt(q.data!.col_totals[ck] ?? 0)}
                  </td>
                ))}
                <td className="sticky right-0 z-10 bg-muted/20 px-3 py-2 text-right tabular-nums">
                  {fmt(q.data.grand_total)}
                </td>
              </tr>
            </tbody>
          </table>
          )}</Paged>
        </TableScroll>
      )}
    </PageContainer>
  );
}


function ControlSelect({
  label, value, onChange, options, renderOption,
}: {
  label: string;
  value: string;
  onChange: (v: string) => void;
  options: string[];
  renderOption?: (v: string) => string;
}) {
  return (
    <div>
      <div className="mb-1 font-mono text-xs uppercase tracking-wider text-muted-foreground">
        {label}
      </div>
      <Select value={value} onValueChange={onChange}>
        <SelectTrigger className="h-9 font-mono text-sm">
          <SelectValue />
        </SelectTrigger>
        <SelectContent>
          {options.map((o) => (
            <SelectItem key={o} value={o} className="font-mono text-sm">
              {renderOption ? renderOption(o) : o}
            </SelectItem>
          ))}
        </SelectContent>
      </Select>
    </div>
  );
}
