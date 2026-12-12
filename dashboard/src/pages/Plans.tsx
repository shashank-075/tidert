import { useState } from "react";
import { Plus, Star, Trash2, Edit3 } from "lucide-react";
import { PageContainer, SectionHeader } from "@/components/admin/Primitives";
import { Button } from "@/components/ui/button";
import {
  Dialog,
  DialogContent,
  DialogDescription,
  DialogFooter,
  DialogHeader,
  DialogTitle,
} from "@/components/ui/dialog";
import { Input } from "@/components/ui/input";
import { Label } from "@/components/ui/label";
import { Textarea } from "@/components/ui/textarea";
import { Badge } from "@/components/ui/badge";
import { TableScroll } from "@/components/ui/table-scroll";
import { toast } from "@/components/ui/use-toast";
import {
  useCreatePlan,
  useDeletePlan,
  usePlans,
  useUpdatePlan,
} from "@/lib/api/plans";
import type { Plan, QuotaDefinition } from "@/lib/api/types";
import { GatewayApiError } from "@/lib/api/client";
import { useCredentialCategories } from "@/lib/api/categories";
import { Paged } from "@/components/admin/Paged";

/**
 * Admin CRUD over /admin/quota/plans/*.
 *
 * The QuotaDefinition is edited as raw JSON in a textarea. A richer
 * builder UI (per-metric forms, sliders for limits, etc.) is planned
 * for Phase 2 - this is the MVP that lets ops define plans now.
 */
export default function Plans() {
  const { data: plans, isLoading, error } = usePlans();
  const [open, setOpen] = useState<{ kind: "create" } | { kind: "edit"; plan: Plan } | null>(
    null,
  );

  return (
    <PageContainer>
      <SectionHeader
        title="Plans"
        description="Tiers, and the default plan."
        action={
          <Button onClick={() => setOpen({ kind: "create" })}>
            <Plus className="mr-1 h-4 w-4" /> New plan
          </Button>
        }
      />

      {error ? (
        <ErrorState err={error} />
      ) : isLoading ? (
        <Loading />
      ) : !plans || plans.length === 0 ? (
        <Empty onCreate={() => setOpen({ kind: "create" })} />
      ) : (
        <Paged rows={plans}>{(pageRows) => (
        <TableScroll maxHeight="70vh">
          <table className="w-full text-sm">
            <thead className="sticky top-0 z-10 border-b border-border bg-muted/95 text-left font-mono text-[10px] uppercase tracking-wider text-muted-foreground backdrop-blur">
              <tr>
                <th className="px-4 py-3 min-w-[120px]">id</th>
                <th className="px-4 py-3 min-w-[160px]">name</th>
                <th className="px-4 py-3 min-w-[280px]">limits (summary)</th>
                <th className="px-4 py-3 min-w-[140px]">updated</th>
                <th className="px-4 py-3 min-w-[100px] text-right">actions</th>
              </tr>
            </thead>
            <tbody className="divide-y divide-border">
              {pageRows.map((p) => (
                <tr key={p.id} className="hover:bg-muted/20">
                  <td className="px-4 py-3 font-mono text-xs">
                    <div className="flex items-center gap-2">
                      <span>{p.id}</span>
                      {p.is_default && (
                        <Badge variant="secondary" className="gap-1 px-1.5 py-0 font-mono text-[9px]">
                          <Star className="h-2.5 w-2.5" /> default
                        </Badge>
                      )}
                    </div>
                  </td>
                  <td className="px-4 py-3">
                    <div className="font-medium">{p.name}</div>
                    {p.description && (
                      <div className="text-xs text-muted-foreground">{p.description}</div>
                    )}
                    <div className="mt-1 flex flex-wrap gap-1">
                      {p.allowed_categories == null ? (
                        <Badge
                          variant="outline"
                          className="border-amber-500/40 bg-amber-500/10 text-amber-600 dark:text-amber-300 font-mono text-[9px]"
                          title="No allowlist: this plan accepts ANY active credential. The router will pick whatever has the best health score, NOT the keys you wanted. Edit and tick 'Restrict to specific credential tiers'."
                        >
                          ⚠ accepts any key
                        </Badge>
                      ) : p.allowed_categories.length === 0 ? (
                        <Badge variant="outline" className="border-destructive/40 text-destructive font-mono text-[9px]">
                          locked (no key reachable)
                        </Badge>
                      ) : (
                        p.allowed_categories.map((c) => (
                          <Badge
                            key={c}
                            variant="outline"
                            className="border-primary/30 bg-primary/10 text-primary font-mono text-[9px]"
                          >
                            {c}
                          </Badge>
                        ))
                      )}
                    </div>
                  </td>
                  <td className="px-4 py-3 font-mono text-[11px] text-muted-foreground">
                    {summarizeQuota(p.quota_def)}
                  </td>
                  <td className="px-4 py-3 font-mono text-[11px] text-muted-foreground">
                    {p.updated_at ? new Date(p.updated_at).toLocaleString() : "—"}
                  </td>
                  <td className="px-4 py-3 text-right">
                    <Button
                      variant="ghost"
                      size="sm"
                      onClick={() => setOpen({ kind: "edit", plan: p })}
                      aria-label={`Edit plan ${p.id}`}
                      title={`Edit plan ${p.id}`}
                    >
                      <Edit3 className="h-4 w-4" />
                    </Button>
                    <DeleteButton plan={p} />
                  </td>
                </tr>
              ))}
            </tbody>
          </table>
        </TableScroll>
        )}</Paged>
      )}

      {open && (
        <PlanDialog
          mode={open.kind}
          initial={open.kind === "edit" ? open.plan : undefined}
          onClose={() => setOpen(null)}
        />
      )}
    </PageContainer>
  );
}

// ── Subviews ─────────────────────────────────────────────────────


function Loading() {
  return (
    <div className="surface rounded-lg p-8 text-center font-mono text-xs text-muted-foreground">
      loading plans…
    </div>
  );
}

function Empty({ onCreate }: { onCreate: () => void }) {
  return (
    <div className="surface rounded-lg p-12 text-center">
      <div className="mb-2 font-mono text-xs uppercase tracking-wider text-muted-foreground">
        no plans yet
      </div>
      <p className="mb-4 text-sm text-muted-foreground">
        Seed default plans by restarting the gateway with{" "}
        <code className="font-mono">config/plans.yaml</code> in place, or create one now.
      </p>
      <Button onClick={onCreate}>
        <Plus className="mr-1 h-4 w-4" /> Create first plan
      </Button>
    </div>
  );
}

function ErrorState({ err }: { err: unknown }) {
  const detail =
    err instanceof GatewayApiError
      ? typeof err.detail === "string"
        ? err.detail
        : JSON.stringify(err.detail)
      : err instanceof Error
        ? err.message
        : String(err);
  return (
    <div className="surface rounded-lg border border-destructive/40 bg-destructive/5 p-6">
      <div className="font-mono text-xs uppercase tracking-wider text-destructive">
        gateway error
      </div>
      <pre className="mt-2 whitespace-pre-wrap break-all font-mono text-xs text-foreground">
        {detail}
      </pre>
    </div>
  );
}

function DeleteButton({ plan }: { plan: Plan }) {
  const del = useDeletePlan();
  return (
    <Button
      variant="ghost"
      size="sm"
      disabled={plan.is_default || del.isPending}
      onClick={async () => {
        if (!confirm(`Delete plan "${plan.id}"? Users on it must be reassigned first.`)) return;
        try {
          await del.mutateAsync(plan.id);
          toast({ title: "Plan deleted", description: plan.id });
        } catch (e) {
          toast({
            title: "Delete failed",
            description:
              e instanceof GatewayApiError
                ? `${e.status}: ${
                    typeof e.detail === "string" ? e.detail : JSON.stringify(e.detail)
                  }`
                : String(e),
            variant: "destructive",
          });
        }
      }}
      title={plan.is_default ? "Cannot delete the default plan" : "Delete"}
      aria-label={plan.is_default ? "Cannot delete the default plan" : `Delete plan ${plan.id}`}
    >
      <Trash2 className="h-4 w-4" />
    </Button>
  );
}

function PlanDialog({
  mode,
  initial,
  onClose,
}: {
  mode: "create" | "edit";
  initial?: Plan;
  onClose: () => void;
}) {
  const [id, setId] = useState(initial?.id ?? "");
  const [name, setName] = useState(initial?.name ?? "");
  const [description, setDescription] = useState(initial?.description ?? "");
  const [isDefault, setIsDefault] = useState(initial?.is_default ?? false);
  const [quotaJson, setQuotaJson] = useState(
    initial ? JSON.stringify(initial.quota_def, null, 2) : DEFAULT_QUOTA,
  );
  const [jsonError, setJsonError] = useState<string | null>(null);
  // allowed_categories tri-state:
  //   - null  → legacy unrestricted (every credential reachable)
  //   - []    → locked plan, no credential reachable
  //   - [...] → strict whitelist
  const [allowedCategoriesRestricted, setAllowedCategoriesRestricted] = useState(
    initial?.allowed_categories != null,
  );
  const [allowedCategories, setAllowedCategories] = useState<string[]>(
    initial?.allowed_categories ?? [],
  );
  const cats = useCredentialCategories();

  const create = useCreatePlan();
  const update = useUpdatePlan(initial?.id ?? "");

  const submit = async () => {
    let parsed: QuotaDefinition;
    try {
      parsed = JSON.parse(quotaJson);
    } catch (e) {
      setJsonError(e instanceof Error ? e.message : String(e));
      return;
    }
    setJsonError(null);

    const allowedCatsPayload = allowedCategoriesRestricted ? allowedCategories : null;
    try {
      if (mode === "create") {
        await create.mutateAsync({
          id: id.trim(),
          name: name.trim(),
          description: description.trim() || null,
          is_default: isDefault,
          quota_def: parsed,
          allowed_categories: allowedCatsPayload,
        });
        toast({ title: "Plan created", description: id });
      } else {
        await update.mutateAsync({
          name: name.trim(),
          description: description.trim() || null,
          is_default: isDefault,
          quota_def: parsed,
          allowed_categories: allowedCatsPayload,
        });
        toast({ title: "Plan updated", description: initial!.id });
      }
      onClose();
    } catch (e) {
      toast({
        title: mode === "create" ? "Create failed" : "Update failed",
        description:
          e instanceof GatewayApiError
            ? `${e.status}: ${
                typeof e.detail === "string" ? e.detail : JSON.stringify(e.detail)
              }`
            : String(e),
        variant: "destructive",
      });
    }
  };

  const busy = create.isPending || update.isPending;

  return (
    <Dialog open onOpenChange={(o) => !o && onClose()}>
      <DialogContent className="max-w-2xl">
        <DialogHeader>
          <DialogTitle>{mode === "create" ? "New plan" : `Edit plan "${initial?.id}"`}</DialogTitle>
          <DialogDescription>
            Plan ID is the immutable slug used by user assignments. Limits are
            written as a QuotaDefinition JSON; see the gateway docs for the
            full shape.
          </DialogDescription>
        </DialogHeader>

        <div className="space-y-3">
          {mode === "create" && (
            <div>
              <Label htmlFor="plan-id" className="font-mono text-[11px] uppercase">id</Label>
              <Input
                id="plan-id"
                value={id}
                onChange={(e) => setId(e.target.value)}
                placeholder="pro"
                className="font-mono text-sm"
              />
            </div>
          )}
          <div>
            <Label htmlFor="plan-name" className="font-mono text-[11px] uppercase">name</Label>
            <Input
              id="plan-name"
              value={name}
              onChange={(e) => setName(e.target.value)}
              placeholder="Pro"
            />
          </div>
          <div>
            <Label htmlFor="plan-desc" className="font-mono text-[11px] uppercase">description</Label>
            <Input
              id="plan-desc"
              value={description ?? ""}
              onChange={(e) => setDescription(e.target.value)}
              placeholder="Paid tier..."
            />
          </div>
          <label className="flex items-center gap-2 text-sm">
            <input
              type="checkbox"
              checked={isDefault}
              onChange={(e) => setIsDefault(e.target.checked)}
              className="h-4 w-4 rounded border-border"
            />
            Default plan (assigned to new users automatically)
          </label>

          <div className={`rounded-md border p-3 space-y-2 ${
            allowedCategoriesRestricted
              ? "border-border"
              : "border-amber-500/40 bg-amber-500/5"
          }`}>
            <label className="flex items-center gap-2 text-sm">
              <input
                type="checkbox"
                checked={allowedCategoriesRestricted}
                onChange={(e) => setAllowedCategoriesRestricted(e.target.checked)}
                className="h-4 w-4 rounded border-border"
              />
              <span className="font-medium">Restrict to specific credential tiers</span>
            </label>
            {!allowedCategoriesRestricted && (
              <p className="text-[11px] text-amber-700 dark:text-amber-300 font-medium">
                ⚠ This plan currently accepts ANY active credential. If you created
                a dedicated key for this plan, the router will NOT necessarily pick
                it — it scores all keys by health and picks the "best" one. Tick
                the box above and select the tier(s) of keys this plan should use.
              </p>
            )}
            <p className="text-[11px] text-muted-foreground">
              When OFF, every active credential is reachable (catch-all).
              When ON, only credentials tagged with the categories below are
              dispatchable by users on this plan. Same model alias visible
              everywhere; the routing layer filters per-plan.
            </p>
            {allowedCategoriesRestricted && (
              <div className="flex flex-wrap gap-2 pt-1">
                {(cats.data?.rows ?? []).map((c) => {
                  const checked = allowedCategories.includes(c.slug);
                  return (
                    <label
                      key={c.slug}
                      className={`inline-flex items-center gap-1.5 rounded-full border px-2.5 py-1 text-xs cursor-pointer transition ${
                        checked
                          ? "border-primary bg-primary/15 text-primary"
                          : "border-border bg-background hover:bg-secondary"
                      }`}
                      title={c.description}
                    >
                      <input
                        type="checkbox"
                        checked={checked}
                        onChange={(e) => {
                          if (e.target.checked) {
                            setAllowedCategories((prev) => [...prev, c.slug]);
                          } else {
                            setAllowedCategories((prev) => prev.filter((s) => s !== c.slug));
                          }
                        }}
                        className="h-3 w-3"
                      />
                      <code className="font-mono">{c.slug}</code>
                    </label>
                  );
                })}
                {(cats.data?.rows ?? []).length === 0 && (
                  <span className="text-xs text-muted-foreground italic">
                    No categories defined yet. Create some on the Categories page.
                  </span>
                )}
                {allowedCategoriesRestricted && allowedCategories.length === 0 && (
                  <div className="text-[11px] text-warning">
                    ⚠ Empty selection = no credential reachable. Users on this plan will get a 403.
                  </div>
                )}
              </div>
            )}
          </div>
          <div>
            <Label htmlFor="plan-quota" className="font-mono text-[11px] uppercase">
              quota_def (JSON)
            </Label>
            <Textarea
              id="plan-quota"
              value={quotaJson}
              onChange={(e) => setQuotaJson(e.target.value)}
              rows={14}
              className="font-mono text-xs"
            />
            {jsonError && (
              <div className="mt-1 font-mono text-[11px] text-destructive">json: {jsonError}</div>
            )}
          </div>
        </div>

        <DialogFooter>
          <Button variant="ghost" onClick={onClose} disabled={busy}>Cancel</Button>
          <Button onClick={submit} disabled={busy}>
            {busy ? "Saving…" : mode === "create" ? "Create" : "Save"}
          </Button>
        </DialogFooter>
      </DialogContent>
    </Dialog>
  );
}

// ── Helpers ──────────────────────────────────────────────────────


const DEFAULT_QUOTA = JSON.stringify(
  {
    requests: { per_minute: 60, per_day: 1000 },
    tokens_total: { per_day: 100000, per_month: 2000000 },
    cost_usd: { per_month: 10.0 },
    messages: { per_day: 500 },
    // Audio transcription caps. Whisper minutes (3600 sec/day = 60 min/day)
    // map to roughly 60 short-form voice messages per day on a free tier.
    audio_seconds: { per_day: 3600, per_month: 36000 },
    transcriptions: { per_day: 200 },
    concurrent_sessions: 5,
  },
  null,
  2,
);

function summarizeQuota(def: QuotaDefinition): string {
  const parts: string[] = [];
  if (def.requests?.per_day?.limit) parts.push(`${def.requests.per_day.limit} req/day`);
  else if (def.requests?.per_minute?.limit)
    parts.push(`${def.requests.per_minute.limit} req/min`);
  if (def.tokens_total?.per_day?.limit)
    parts.push(`${formatInt(def.tokens_total.per_day.limit)} tok/day`);
  if (def.cost_usd?.per_month?.limit) parts.push(`$${def.cost_usd.per_month.limit}/mo`);
  if (def.audio_seconds?.per_day?.limit)
    parts.push(`${Math.round(def.audio_seconds.per_day.limit / 60)} audio min/day`);
  if (def.transcriptions?.per_day?.limit)
    parts.push(`${def.transcriptions.per_day.limit} transcriptions/day`);
  if (def.concurrent_sessions) parts.push(`${def.concurrent_sessions} concurrent`);
  return parts.join(" · ") || "no limits";
}

function formatInt(n: number): string {
  if (n >= 1e6) return `${(n / 1e6).toFixed(1)}M`;
  if (n >= 1e3) return `${(n / 1e3).toFixed(0)}k`;
  return String(n);
}
