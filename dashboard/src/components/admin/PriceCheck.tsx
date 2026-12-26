import { useMemo, useState } from "react";
import { AlertTriangle, Loader2, RefreshCw, ScanSearch } from "lucide-react";
import { toast } from "sonner";
import { Button } from "@/components/ui/button";
import { Badge } from "@/components/ui/badge";
import { Checkbox } from "@/components/ui/checkbox";
import { Dialog, DialogContent, DialogDescription, DialogHeader, DialogTitle, DialogTrigger } from "@/components/ui/dialog";
import {
  useImportPrices,
  usePriceAlerts,
  usePriceCheck,
  useRefreshPriceCheck,
  type ModelPriceCheck,
  type PriceStatus,
} from "@/lib/api/pricing";
import { Paged } from "@/components/admin/Paged";

const STATUS: Record<PriceStatus, { label: string; cls: string }> = {
  ok: { label: "matches", cls: "border-success/40 text-success" },
  missing_price: { label: "no price", cls: "border-destructive/50 text-destructive" },
  differs: { label: "differs", cls: "border-warning/50 text-warning" },
  incomplete: { label: "incomplete", cls: "border-primary/40 text-primary" },
  not_found: { label: "not in catalogs", cls: "border-border text-muted-foreground" },
};

const FIELD: Record<string, string> = {
  cost_per_1k_input_tokens: "input",
  cost_per_1k_output_tokens: "output",
  cost_per_1k_cache_read_tokens: "cache read",
  cost_per_1k_cache_write_tokens: "cache write",
  cost_per_web_search: "web search",
  price_tiers: "long-prompt tiers",
};

function perMillion(field: string, v: number): string {
  if (field === "price_tiers") return `${v} tier${v === 1 ? "" : "s"}`;
  if (field === "cost_per_web_search") return `$${v}`;
  return `$${(v * 1000).toFixed(v * 1000 < 0.1 ? 4 : 2)}/M`;
}

const ORDER: PriceStatus[] = ["missing_price", "differs", "incomplete", "not_found", "ok"];

function Row({ c, checked, onToggle }: { c: ModelPriceCheck; checked: boolean; onToggle: () => void }) {
  const importable = c.status !== "ok" && c.status !== "not_found";
  return (
    <tr className="border-t border-border/40 align-top">
      <td className="py-2 pr-2">
        {importable && <Checkbox checked={checked} onCheckedChange={onToggle} aria-label={`select ${c.model.alias}`} />}
      </td>
      <td className="py-2 pr-3">
        <div className="font-mono text-xs font-medium">{c.model.alias}</div>
        <div className="font-mono text-xs text-muted-foreground">
          {c.model.provider_slug} · {c.model.real_model_id}
        </div>
      </td>
      <td className="py-2 pr-3">
        <Badge variant="outline" className={`font-mono text-xs ${STATUS[c.status].cls}`}>
          {STATUS[c.status].label}
        </Badge>
      </td>
      <td className="py-2 text-xs">
        {c.diffs.map((d) => (
          <div key={d.field} className="font-mono">
            {FIELD[d.field] ?? d.field}: <span className="text-muted-foreground">{perMillion(d.field, d.current)}</span>
            {" → "}
            {perMillion(d.field, d.catalog)}
          </div>
        ))}
        {c.catalog && (
          <div className="text-xs text-muted-foreground">
            {c.catalog.source}: {c.catalog.key}
          </div>
        )}
      </td>
    </tr>
  );
}

export function PriceCheckDialog() {
  const [open, setOpen] = useState(false);
  const [picked, setPicked] = useState<Set<string>>(new Set());
  const check = usePriceCheck(open);
  const refresh = useRefreshPriceCheck();
  const imp = useImportPrices();
  const rows = useMemo(
    () =>
      [...(check.data?.models ?? [])].sort(
        (a, b) => ORDER.indexOf(a.status) - ORDER.indexOf(b.status) || a.model.alias.localeCompare(b.model.alias),
      ),
    [check.data],
  );
  const importable = rows.filter((r) => r.status !== "ok" && r.status !== "not_found").map((r) => r.model.alias);

  const toggle = (a: string) =>
    setPicked((s) => {
      const n = new Set(s);
      if (n.has(a)) n.delete(a);
      else n.add(a);
      return n;
    });

  const doImport = async () => {
    try {
      const r = await imp.mutateAsync([...picked]);
      toast.success(`Catalog prices set on ${r.imported.length} model${r.imported.length === 1 ? "" : "s"}`);
      setPicked(new Set());
      check.refetch();
    } catch (e) {
      toast.error(`Import failed: ${(e as Error).message}`);
    }
  };

  return (
    <Dialog open={open} onOpenChange={setOpen}>
      <DialogTrigger asChild>
        <Button size="sm" variant="outline">
          <ScanSearch className="mr-1 h-4 w-4" />
          Check prices
        </Button>
      </DialogTrigger>
      <DialogContent className="max-h-[85vh] max-w-4xl overflow-y-auto">
        <DialogHeader>
          <DialogTitle>Prices against the public catalogs</DialogTitle>
          <DialogDescription>
            Each model compared with the prices its own provider publishes (OpenRouter's for an OpenRouter model, the
            provider's for a direct one). Nothing changes unless you select models; your margin and cost source are
            kept.
          </DialogDescription>
        </DialogHeader>
        {check.isLoading && (
          <div className="flex items-center gap-2 py-8 text-sm text-muted-foreground">
            <Loader2 className="h-4 w-4 animate-spin" /> Reading the catalogs…
          </div>
        )}
        {check.error && <div className="py-4 text-sm text-destructive">{(check.error as Error).message}</div>}
        {check.data && (
          <>
            <div className="flex flex-wrap items-center gap-2 text-xs text-muted-foreground">
              {check.data.sources.map((s) => (
                <Badge key={s.name} variant="outline" className={s.ok ? "" : "border-destructive/50 text-destructive"} title={s.error ?? s.url}>
                  {s.name}: {s.ok ? `${s.models} models` : "unreachable"}
                </Badge>
              ))}
              <span>tolerance {check.data.drift_percent}% · checked {new Date(check.data.checked_at).toLocaleString()}</span>
              <Button size="sm" variant="ghost" className="ml-auto h-7" disabled={refresh.isPending} onClick={() => refresh.mutate()}>
                <RefreshCw className={`mr-1 h-3.5 w-3.5 ${refresh.isPending ? "animate-spin" : ""}`} /> Fetch again
              </Button>
            </div>
            <Paged rows={rows}>{(pageRows) => (
            <table className="mt-2 w-full text-left">
              <tbody>
                {pageRows.map((c) => (
                  <Row key={c.model.alias} c={c} checked={picked.has(c.model.alias)} onToggle={() => toggle(c.model.alias)} />
                ))}
                {rows.length === 0 && (
                  <tr>
                    <td className="py-6 text-center text-sm text-muted-foreground">No model priced per token yet.</td>
                  </tr>
                )}
              </tbody>
            </table>
            )}</Paged>
            <div className="sticky bottom-0 flex items-center justify-between gap-2 border-t border-border bg-background pt-3">
              <Button size="sm" variant="ghost" disabled={importable.length === 0} onClick={() => setPicked(new Set(importable))}>
                Select all {importable.length} to fix
              </Button>
              <Button size="sm" disabled={picked.size === 0 || imp.isPending} onClick={doImport}>
                Use catalog prices for {picked.size} model{picked.size === 1 ? "" : "s"}
              </Button>
            </div>
          </>
        )}
      </DialogContent>
    </Dialog>
  );
}

export function PriceCheckButton() {
  const alerts = usePriceAlerts();
  if (!alerts.data?.enabled) return null;
  return <PriceCheckDialog />;
}

export function PriceAlertsBanner() {
  const alerts = usePriceAlerts();
  const n = alerts.data?.alerts.length ?? 0;
  if (!alerts.data?.enabled || n === 0) return null;
  const missing = alerts.data.alerts.filter((a) => a.status === "missing_price").length;
  return (
    <div className="mb-4 flex items-start gap-3 rounded-xl border border-warning/40 bg-warning/5 p-3 text-sm">
      <AlertTriangle className="mt-0.5 h-4 w-4 shrink-0 text-warning" />
      <div className="flex-1">
        <div className="font-medium">
          {n} model{n === 1 ? "" : "s"} priced differently from the public catalogs
          {missing > 0 && `, ${missing} with no price at all (billed $0 unless the provider reports a cost)`}
        </div>
        <div className="text-xs text-muted-foreground">
          {alerts.data.alerts
            .slice(0, 6)
            .map((a) => a.model.alias)
            .join(", ")}
          {n > 6 && ` and ${n - 6} more`} · checked {alerts.data.report ? new Date(alerts.data.report.checked_at).toLocaleString() : ""}
        </div>
      </div>
      <PriceCheckDialog />
    </div>
  );
}
