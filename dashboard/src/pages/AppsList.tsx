import { useMemo, useState } from "react";
import { Link } from "react-router-dom";
import { Layers3, Search, X } from "lucide-react";
import { PageContainer, SectionHeader } from "@/components/admin/Primitives";
import { Input } from "@/components/ui/input";
import { Button } from "@/components/ui/button";
import { TableScroll } from "@/components/ui/table-scroll";
import {
  Select, SelectContent, SelectItem, SelectTrigger, SelectValue,
} from "@/components/ui/select";
import { useUsageByApp } from "@/lib/api/usage";
import { Paged } from "@/components/admin/Paged";

type SortKey = "tokens_total" | "cost_usd" | "requests" | "users" | "agents" | "sessions" | "last_seen_at";
type SortDir = "asc" | "desc";

/**
 * Top-level apps index. Lists every app the cluster has seen in the
 * last N days, sorted by tokens. Click an app -> AppDetail.
 */
export default function AppsList() {
  const [days, setDays] = useState<number>(30);
  const [filter, setFilter] = useState<string>("");
  const [sortKey, setSortKey] = useState<SortKey>("tokens_total");
  const [sortDir, setSortDir] = useState<SortDir>("desc");
  const q = useUsageByApp(days, 200);

  const apps = useMemo(() => {
    const all = q.data?.apps ?? [];
    const f = filter.trim().toLowerCase();
    const filtered = f ? all.filter((a) => a.app_id.toLowerCase().includes(f)) : all;
    const sorted = [...filtered].sort((a, b) => {
      const av = (a as any)[sortKey];
      const bv = (b as any)[sortKey];
      if (av == null && bv == null) return 0;
      if (av == null) return 1;
      if (bv == null) return -1;
      const cmp = av < bv ? -1 : av > bv ? 1 : 0;
      return sortDir === "desc" ? -cmp : cmp;
    });
    return sorted;
  }, [q.data, filter, sortKey, sortDir]);

  const toggleSort = (key: SortKey) => {
    if (sortKey === key) setSortDir(sortDir === "desc" ? "asc" : "desc");
    else { setSortKey(key); setSortDir("desc"); }
  };

  return (
    <PageContainer>
      <SectionHeader
        title="Apps"
        description="Apps by tokens."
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

      <div className="mb-4 flex items-center gap-2">
        <div className="relative flex-1 max-w-sm">
          <Search className="absolute left-2 top-1/2 h-4 w-4 -translate-y-1/2 text-muted-foreground" />
          <Input
            placeholder="filter by app id..."
            value={filter}
            onChange={(e) => setFilter(e.target.value)}
            className="pl-8 pr-8 font-mono text-sm"
          />
          {filter && (
            <Button
              variant="ghost"
              size="sm"
              onClick={() => setFilter("")}
              className="absolute right-1 top-1/2 h-6 w-6 -translate-y-1/2 p-0"
            >
              <X className="h-3 w-3" />
            </Button>
          )}
        </div>
        {filter && (
          <span className="font-mono text-xs text-muted-foreground">
            {apps.length} match{apps.length !== 1 ? "es" : ""}
          </span>
        )}
      </div>

      {q.isLoading ? (
        <div className="mt-4 space-y-2">
          {Array.from({ length: 5 }).map((_, i) => (
            <div key={i} className="h-10 animate-pulse rounded bg-muted/40" />
          ))}
        </div>
      ) : apps.length === 0 ? (
        <div className="mt-4 rounded-md border border-border/30 bg-card/20 p-6 text-center font-mono text-sm text-muted-foreground">
          {filter ? `No apps match "${filter}"` : `No apps recorded in the last ${days} day${days !== 1 ? "s" : ""}.`}
        </div>
      ) : (
        <TableScroll
          maxHeight="70vh"
          surface={false}
          className="mt-4 rounded-lg border border-border/40 bg-card/30"
        >
          <Paged rows={apps}>{(pageRows) => (
          <table className="w-full text-base">
            <thead className="sticky top-0 z-10 bg-card/95 backdrop-blur">
              <tr className="border-b border-border/30 text-left font-mono text-xs uppercase tracking-wider text-muted-foreground">
                <th className="px-4 py-3 font-normal min-w-[200px]">app</th>
                <SortHead label="requests" k="requests" cur={sortKey} dir={sortDir} onClick={toggleSort} />
                <SortHead label="tokens" k="tokens_total" cur={sortKey} dir={sortDir} onClick={toggleSort} />
                <SortHead label="cost" k="cost_usd" cur={sortKey} dir={sortDir} onClick={toggleSort} />
                <SortHead label="users" k="users" cur={sortKey} dir={sortDir} onClick={toggleSort} />
                <SortHead label="agents" k="agents" cur={sortKey} dir={sortDir} onClick={toggleSort} />
                <SortHead label="sessions" k="sessions" cur={sortKey} dir={sortDir} onClick={toggleSort} />
                <th
                  className="px-4 py-3 text-right font-normal min-w-[90px]"
                  title="Average upstream latency in milliseconds"
                >
                  avg ms
                </th>
                <SortHead label="last seen" k="last_seen_at" cur={sortKey} dir={sortDir} onClick={toggleSort} />
              </tr>
            </thead>
            <tbody className="font-mono text-sm">
              {pageRows.map((a) => (
                <tr key={a.app_id} className="border-b border-border/10 hover:bg-muted/20">
                  <td className="px-4 py-2.5">
                    <Link
                      to={`/apps/${encodeURIComponent(a.app_id)}`}
                      className="inline-flex items-center gap-1.5 text-primary hover:underline"
                    >
                      <Layers3 className="h-4 w-4" />
                      {a.app_id}
                    </Link>
                  </td>
                  <td className="px-4 py-2.5 text-right">{a.requests.toLocaleString()}</td>
                  <td className="px-4 py-2.5 text-right">{fmtBigInt(a.tokens_total)}</td>
                  <td className="px-4 py-2.5 text-right">${a.cost_usd.toFixed(6)}</td>
                  <td className="px-4 py-2.5 text-right">{a.users}</td>
                  <td className="px-4 py-2.5 text-right">{a.agents}</td>
                  <td className="px-4 py-2.5 text-right">{a.sessions}</td>
                  <td className="px-4 py-2.5 text-right text-muted-foreground">{a.avg_latency_ms ?? "-"}</td>
                  <td className="px-4 py-2.5 text-right text-muted-foreground">
                    {a.last_seen_at ? new Date(a.last_seen_at).toLocaleString() : "-"}
                  </td>
                </tr>
              ))}
            </tbody>
          </table>
          )}</Paged>
        </TableScroll>
      )}
    </PageContainer>
  );
}

function fmtBigInt(n: number): string {
  if (n >= 1e9) return `${(n / 1e9).toFixed(1)}B`;
  if (n >= 1e6) return `${(n / 1e6).toFixed(1)}M`;
  if (n >= 1e3) return `${(n / 1e3).toFixed(1)}k`;
  return String(Math.round(n));
}

function SortHead({
  label, k, cur, dir, onClick,
}: {
  label: string;
  k: SortKey;
  cur: SortKey;
  dir: SortDir;
  onClick: (k: SortKey) => void;
}) {
  const active = cur === k;
  return (
    <th
      className={`cursor-pointer select-none px-4 py-3 text-right font-normal hover:text-foreground ${
        active ? "text-foreground" : ""
      }`}
      onClick={() => onClick(k)}
    >
      {label}
      <span className="ml-1 text-[10px] opacity-60">
        {active ? (dir === "desc" ? "▼" : "▲") : "↕"}
      </span>
    </th>
  );
}
