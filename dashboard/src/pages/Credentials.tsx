import { useEffect, useState } from "react";
import { useSearchParams } from "react-router-dom";
import { Activity, ChevronDown, ChevronRight, KeyRound, Pencil, Plus, RefreshCw, Search, ShieldCheck, Trash2, X } from "lucide-react";
import { PageContainer, SectionHeader } from "@/components/admin/Primitives";
import { Alert, AlertDescription, AlertTitle } from "@/components/ui/alert";
import { Badge } from "@/components/ui/badge";
import { Button } from "@/components/ui/button";
import {
  Dialog, DialogContent, DialogDescription, DialogHeader, DialogTitle, DialogTrigger,
} from "@/components/ui/dialog";
import { Input } from "@/components/ui/input";
import { Label } from "@/components/ui/label";
import {
  Select, SelectContent, SelectItem, SelectTrigger, SelectValue,
} from "@/components/ui/select";
import {
  Popover, PopoverContent, PopoverTrigger,
} from "@/components/ui/popover";
import { TableScroll } from "@/components/ui/table-scroll";
import { toast } from "sonner";
import { DynamicCredentialForm } from "@/components/admin/DynamicCredentialForm";
import { useCredentialCategories } from "@/lib/api/categories";
import { usePlans } from "@/lib/api/plans";
import type { Plan } from "@/lib/api/types";
import {
  CredentialHealth,
  CredentialRow,
  ProviderRow,
  RouteRow,
  useCreateCredential,
  useCredentials,
  useCredentialsHealth,
  useDeleteCredential,
  usePatchCredential,
  useProviders,
  useRefreshOAuthCredential,
  useRotateCredential,
  useRoutes,
} from "@/lib/api/config";
import { useDiagTestCredential } from "@/lib/api/diag";

// OAuth-backed provider slugs eligible for the "Refresh token" button.
// Mirrors background.RefreshCredentialNow's switch in gateway-go. Any
// other provider only supports rotate (paste a new value).
const OAUTH_PROVIDERS = new Set([
  "claude_code",
  "github_copilot",
  "google",
  "notion",
  "slack",
  "discord",
]);

function CredRefreshButton({
  credId,
  providerSlug,
}: {
  credId: string;
  providerSlug: string;
}) {
  const refresh = useRefreshOAuthCredential();
  const onClick = async () => {
    try {
      await refresh.mutateAsync(credId);
      toast.success(`Refreshed ${providerSlug} token`);
    } catch (exc) {
      toast.error(`Refresh failed: ${(exc as Error).message}`);
    }
  };
  return (
    <Button
      size="icon"
      variant="ghost"
      className="h-7 w-7"
      title="Force-refresh the OAuth access_token now (skips the 10min safety window)"
      aria-label="Force-refresh OAuth access token"
      onClick={onClick}
      disabled={refresh.isPending}
    >
      <RefreshCw className={`h-3.5 w-3.5 ${refresh.isPending ? "animate-spin" : ""}`} />
    </Button>
  );
}

function CredTestButton({ credId }: { credId: string }) {
  const test = useDiagTestCredential();
  const onClick = async () => {
    try {
      const r = await test.mutateAsync(credId);
      if (r.ok) {
        toast.success(`Reached ${r.provider} in ${r.latency_ms}ms`);
      } else {
        toast.error(`Test failed: ${r.error || "unknown"}`);
      }
    } catch (e) {
      toast.error(`Test error: ${(e as Error).message}`);
    }
  };
  return (
    <Button
      size="icon"
      variant="ghost"
      className="h-7 w-7"
      title="Test credential (ping upstream)"
      aria-label="Test credential by pinging upstream"
      onClick={onClick}
      disabled={test.isPending}
    >
      <Activity className={`h-3.5 w-3.5 ${test.isPending ? "animate-pulse" : ""}`} />
    </Button>
  );
}

function NewCredentialForm({
  onDone,
  initialProviderSlug = "",
}: {
  onDone: () => void;
  initialProviderSlug?: string;
}) {
  const providers = useProviders();
  const cats = useCredentialCategories();
  const plans = usePlans();
  const create = useCreateCredential();
  const [providerSlug, setProviderSlug] = useState(initialProviderSlug);
  const [label, setLabel] = useState("Production");
  // Tier tag. Empty string = uncategorised (visible only to plans
  // with allowed_categories=NULL i.e. legacy unrestricted).
  const [category, setCategory] = useState<string>("");

  const provider = (providers.data?.rows ?? []).find((p) => p.slug === providerSlug) ?? null;
  const plansList: Plan[] = plans.data ?? [];
  // For each category slug, the list of plans that whitelist it. A plan
  // with allowed_categories=null reaches every credential regardless of
  // tier, so we surface that distinction in the option label.
  const plansForCat = (slug: string): Plan[] =>
    plansList.filter((p) => p.allowed_categories != null && p.allowed_categories.includes(slug));
  const catchAllPlans = plansList.filter((p) => p.allowed_categories == null);

  return (
    <div className="grid gap-4">
      <div className="grid grid-cols-2 gap-3">
        <div>
          <Label className="text-xs">Provider</Label>
          <Select value={providerSlug} onValueChange={setProviderSlug}>
            <SelectTrigger>
              <SelectValue placeholder="Pick a provider" />
            </SelectTrigger>
            <SelectContent>
              {(providers.data?.rows ?? []).map((p: ProviderRow) => (
                <SelectItem key={p.slug} value={p.slug}>
                  {p.name} <span className="opacity-60">({p.auth_type})</span>
                </SelectItem>
              ))}
            </SelectContent>
          </Select>
        </div>
        <div>
          <Label className="text-xs">Label</Label>
          <Input
            value={label}
            onChange={(e) => setLabel(e.target.value)}
            placeholder="Production / Dev / Team-A"
          />
        </div>
      </div>
      <div>
        <Label className="text-xs">Tier — controls which plans will use this key</Label>
        <Select value={category || "__none__"} onValueChange={(v) => setCategory(v === "__none__" ? "" : v)}>
          <SelectTrigger>
            <SelectValue placeholder="Uncategorised" />
          </SelectTrigger>
          <SelectContent>
            <SelectItem value="__none__">
              <div className="flex flex-col">
                <span className="italic text-muted-foreground">uncategorised</span>
                <span className="text-[10px] text-muted-foreground">
                  reachable only by {catchAllPlans.length} catch-all plan
                  {catchAllPlans.length !== 1 && "s"}
                  {catchAllPlans.length > 0 && `: ${catchAllPlans.map((p) => p.name).join(", ")}`}
                </span>
              </div>
            </SelectItem>
            {(cats.data?.rows ?? []).map((c) => {
              const inPlans = plansForCat(c.slug);
              const allPlansThatReach = [...inPlans, ...catchAllPlans];
              return (
                <SelectItem key={c.slug} value={c.slug}>
                  <div className="flex flex-col">
                    <span>
                      <code className="font-mono text-xs mr-1">{c.slug}</code> {c.name}
                    </span>
                    <span className="text-[10px] text-muted-foreground">
                      {allPlansThatReach.length === 0 ? (
                        <span className="text-amber-600 dark:text-amber-400">
                          ⚠ no plan whitelists this tier yet — key will be unreachable
                        </span>
                      ) : (
                        <>used by: {allPlansThatReach.map((p) => p.name).join(", ")}</>
                      )}
                    </span>
                  </div>
                </SelectItem>
              );
            })}
          </SelectContent>
        </Select>
        {category === "" && catchAllPlans.length === 0 && (
          <p className="mt-1 text-[10px] text-amber-700 dark:text-amber-300 font-medium">
            ⚠ No plan currently accepts uncategorised keys. This credential will
            not be picked by the router until you tag it OR set a plan's
            allowed_categories to null.
          </p>
        )}
        {category !== "" && plansForCat(category).length === 0 && (
          <p className="mt-1 text-[10px] text-amber-700 dark:text-amber-300 font-medium">
            ⚠ Tier "{category}" is not in any plan's allowed_categories. Edit
            the target plan on the Plans page and tick "{category}" so users
            on that plan can dispatch through this key.
          </p>
        )}
        <p className="mt-1 text-[10px] text-muted-foreground">
          A tier is just a label. The plan→tier mapping (allowed_categories)
          is what actually routes traffic. Pick a tier that the right plans
          already whitelist.
        </p>
      </div>
      <DynamicCredentialForm
        provider={provider}
        label={label}
        submitLabel={create.isPending ? "Saving..." : "Add credential"}
        busy={create.isPending}
        onAutoConnected={() => onDone()}
        onSubmit={async (secret_data) => {
          if (!provider || !label) return;
          try {
            await create.mutateAsync({
              provider_slug: provider.slug,
              label,
              secret_data,
              category: category || undefined,
            });
            toast.success(`Credential "${label}" added for ${provider.slug}`);
            onDone();
          } catch (exc) {
            toast.error(`Add failed: ${(exc as Error).message}`);
          }
        }}
      />
    </div>
  );
}

function RotateForm({
  credential,
  provider,
  onDone,
}: {
  credential: CredentialRow;
  provider: ProviderRow | null;
  onDone: () => void;
}) {
  const rotate = useRotateCredential();
  return (
    <div className="grid gap-4">
      <div className="text-xs text-muted-foreground">
        Rotating <code className="font-mono">{credential.label}</code> for{" "}
        <code className="font-mono">{credential.provider_slug}</code>. Old
        masked values:{" "}
        {Object.entries(credential.masked_fields).length > 0 ? (
          <ul className="mt-1 space-y-0.5">
            {Object.entries(credential.masked_fields).map(([k, v]) => (
              <li key={k}>
                <code className="font-mono">{k}</code>: {v}
              </li>
            ))}
          </ul>
        ) : (
          <code className="font-mono">{credential.masked_value}</code>
        )}
      </div>
      <DynamicCredentialForm
        provider={provider}
        label={credential.label}
        submitLabel={rotate.isPending ? "Rotating..." : "Rotate"}
        busy={rotate.isPending}
        onAutoConnected={() => onDone()}
        onSubmit={async (secret_data) => {
          try {
            await rotate.mutateAsync({ id: credential.id, secret_data });
            toast.success("Credential rotated");
            onDone();
          } catch (exc) {
            toast.error(`Rotate failed: ${(exc as Error).message}`);
          }
        }}
      />
    </div>
  );
}

// Inline tier editor: a clickable badge that opens a popover with the
// list of categories. A null/empty value clears the tier (sets
// gateway_credentials.category=NULL). The PATCH is fire-and-forget; the
// parent row re-renders via TanStack Query cache invalidation.
function CategoryPicker({
  current,
  onChange,
}: {
  current: string | null | undefined;
  onChange: (next: string | null) => Promise<void> | void;
}) {
  const cats = useCredentialCategories();
  const [open, setOpen] = useState(false);
  const [saving, setSaving] = useState(false);
  const rows = cats.data?.rows ?? [];

  const handlePick = async (next: string | null) => {
    if ((next ?? "") === (current ?? "")) {
      setOpen(false);
      return;
    }
    setSaving(true);
    try {
      await onChange(next);
      setOpen(false);
    } finally {
      setSaving(false);
    }
  };

  return (
    <Popover open={open} onOpenChange={setOpen}>
      <PopoverTrigger asChild>
        <button
          type="button"
          disabled={saving}
          className="inline-flex items-center gap-1 cursor-pointer focus:outline-none"
          title="Click to change tier"
          aria-label={current ? `Change tier (currently ${current})` : "Set credential tier (currently uncategorized)"}
        >
          {current ? (
            <Badge
              variant="outline"
              className="border-primary/30 bg-primary/10 text-primary font-mono text-[10px] hover:border-primary hover:bg-primary/20 transition"
            >
              {current}
              <Pencil className="ml-1 h-2.5 w-2.5 opacity-60" />
            </Badge>
          ) : (
            <Badge
              variant="outline"
              className="border-muted-foreground/30 text-muted-foreground font-mono text-[10px] hover:border-foreground hover:text-foreground transition"
            >
              uncategorized
              <Pencil className="ml-1 h-2.5 w-2.5 opacity-60" />
            </Badge>
          )}
        </button>
      </PopoverTrigger>
      <PopoverContent align="start" className="w-56 p-1">
        <div className="px-2 py-1.5 text-[10px] uppercase tracking-wider font-mono text-muted-foreground">
          Change tier
        </div>
        <button
          type="button"
          onClick={() => handlePick(null)}
          disabled={saving}
          className={`w-full text-left px-2 py-1.5 rounded-sm text-xs flex items-center justify-between hover:bg-accent ${
            !current ? "bg-accent/60 font-medium" : ""
          }`}
        >
          <span className="italic text-muted-foreground">uncategorized</span>
          {!current && <span className="text-[10px]">✓</span>}
        </button>
        {rows.length === 0 && (
          <div className="px-2 py-1.5 text-[10px] text-muted-foreground italic">
            No tiers defined yet. Create one on the Categories page.
          </div>
        )}
        {rows.map((cat) => (
          <button
            key={cat.slug}
            type="button"
            onClick={() => handlePick(cat.slug)}
            disabled={saving}
            className={`w-full text-left px-2 py-1.5 rounded-sm text-xs flex items-center justify-between hover:bg-accent ${
              current === cat.slug ? "bg-accent/60 font-medium" : ""
            }`}
          >
            <span>
              <code className="font-mono text-[11px] mr-1">{cat.slug}</code>
              <span className="text-muted-foreground">{cat.name}</span>
            </span>
            {current === cat.slug && <span className="text-[10px]">✓</span>}
          </button>
        ))}
      </PopoverContent>
    </Popover>
  );
}

function CredentialRowItem({
  c,
  healthByCred,
  routesForCred,
  reachablePlans,
  isExpanded,
  onToggleExpand,
  onPatch,
  onRotate,
  onDelete,
}: {
  c: CredentialRow;
  healthByCred: Map<string, CredentialHealth>;
  routesForCred: RouteRow[];
  reachablePlans: Plan[];
  isExpanded: boolean;
  onToggleExpand: () => void;
  onPatch: (body: { status?: "active" | "disabled"; category?: string }) => Promise<unknown>;
  onRotate: () => void;
  onDelete: () => void;
}) {
  const health = healthByCred.get(c.id);
  return (
    <div>
    <div className="grid grid-cols-[1.1fr_1fr_2fr_0.7fr_1.3fr_auto] items-center gap-3 px-4 py-3 hover:bg-secondary/30">
      <button
        type="button"
        onClick={onToggleExpand}
        className="flex items-center gap-1 text-left font-mono text-xs hover:text-foreground"
        title={isExpanded ? "Hide details" : "Show routes + pool + health"}
      >
        {isExpanded ? (
          <ChevronDown className="h-3 w-3 text-muted-foreground shrink-0" />
        ) : (
          <ChevronRight className="h-3 w-3 text-muted-foreground shrink-0" />
        )}
        <span className="truncate">{c.provider_slug}</span>
      </button>
      <div className="min-w-0">
        <div className="text-sm font-medium truncate">{c.label}</div>
        <div className="mt-0.5 flex flex-wrap items-center gap-1">
          <CategoryPicker
            current={c.category}
            onChange={async (next) => {
              try {
                await onPatch({ category: next ?? "" });
                toast.success(next ? `Tier set to "${next}"` : "Tier cleared");
              } catch {
                /* toast already shown */
              }
            }}
          />
          {reachablePlans.length > 0 ? (
            <span
              className="text-[10px] text-muted-foreground"
              title={`Plans that can dispatch through this key:\n${reachablePlans.map((p) => p.name).join(", ")}`}
            >
              · used by{" "}
              <span className="font-mono">
                {reachablePlans.length === 1
                  ? reachablePlans[0].name
                  : `${reachablePlans.length} plans`}
              </span>
            </span>
          ) : (
            <span
              className="text-[10px] text-amber-700 dark:text-amber-300 font-medium"
              title="No plan accepts this category. Add this category to a plan's allowed_categories on the Plans page."
            >
              · not reachable by any plan
            </span>
          )}
        </div>
      </div>
      <div className="font-mono text-xs text-muted-foreground space-y-0.5 truncate">
        {Object.entries(c.masked_fields).length > 0 ? (
          Object.entries(c.masked_fields).map(([k, v]) => (
            <div key={k} className="truncate">
              <span className="opacity-60">{k}</span> = {v}
            </div>
          ))
        ) : (
          <code>{c.masked_value}</code>
        )}
      </div>
      <div>
        <Badge
          variant={c.status === "active" ? "default" : "outline"}
          className={
            c.status === "active"
              ? "bg-success/15 text-success hover:bg-success/15"
              : "text-muted-foreground"
          }
        >
          {c.status}
        </Badge>
      </div>
      <RoutingCell health={health} />
      <div className="flex items-center justify-end gap-1">
        <CredTestButton credId={c.id} />
        {OAUTH_PROVIDERS.has(c.provider_slug) && (
          <CredRefreshButton credId={c.id} providerSlug={c.provider_slug} />
        )}
        <Button
          size="icon"
          variant="ghost"
          className="h-7 w-7"
          title="Rotate"
          aria-label={`Rotate credential ${c.label}`}
          onClick={onRotate}
        >
          <KeyRound className="h-3.5 w-3.5" />
        </Button>
        <Button
          size="icon"
          variant="ghost"
          className="h-7 w-7"
          title={c.status === "active" ? "Disable" : "Enable"}
          aria-label={c.status === "active" ? `Disable credential ${c.label}` : `Enable credential ${c.label}`}
          onClick={async () => {
            try {
              await onPatch({
                status: c.status === "active" ? "disabled" : "active",
              });
              toast.success(c.status === "active" ? "Disabled" : "Enabled");
            } catch {
              /* */
            }
          }}
        >
          <Pencil className="h-3.5 w-3.5" />
        </Button>
        <Button
          size="icon"
          variant="ghost"
          className="h-7 w-7 text-destructive hover:text-destructive"
          onClick={onDelete}
          aria-label={`Delete credential ${c.label}`}
          title={`Delete credential ${c.label}`}
        >
          <Trash2 className="h-3.5 w-3.5" />
        </Button>
      </div>
    </div>
    {isExpanded && (
      <CredentialDrillPanel
        routes={routesForCred}
        health={health}
      />
    )}
    </div>
  );
}

function CredentialDrillPanel({
  routes,
  health,
}: {
  routes: RouteRow[];
  health: CredentialHealth | undefined;
}) {
  return (
    <div className="border-t border-border bg-secondary/20 px-6 py-4 grid gap-4 md:grid-cols-[2fr_1fr]">
      <div>
        <div className="font-mono text-[10px] uppercase tracking-wider text-muted-foreground mb-2">
          Routes bound to this credential ({routes.length})
        </div>
        {routes.length === 0 ? (
          <div className="text-xs text-muted-foreground">
            No route uses this credential. The dispatcher will fall back to
            another credential, or to the legacy env var.
          </div>
        ) : (
          <div className="flex flex-col gap-1">
            {routes
              .slice()
              .sort((a, b) =>
                a.model_alias === b.model_alias
                  ? a.priority - b.priority
                  : a.model_alias.localeCompare(b.model_alias),
              )
              .map((r) => (
                <div
                  key={r.id}
                  className="grid grid-cols-[auto_1fr_auto] items-center gap-2 rounded border border-border bg-background px-2.5 py-1.5"
                >
                  <Badge
                    variant={r.priority === 0 ? "default" : "outline"}
                    className="font-mono text-[10px] w-16 justify-center"
                  >
                    {r.priority === 0 ? "PRIMARY" : `P${r.priority}`}
                  </Badge>
                  <div className="min-w-0">
                    <div className="font-mono text-[11.5px] truncate">
                      {r.model_alias}
                    </div>
                    <div className="font-mono text-[10px] text-muted-foreground truncate">
                      → {r.provider_slug} · {r.real_model_id}
                    </div>
                  </div>
                  {r.is_blocked ? (
                    <Badge
                      variant="outline"
                      className="border-destructive/40 text-destructive font-mono text-[10px]"
                      title={r.last_error || "Marked unhealthy"}
                    >
                      blocked
                    </Badge>
                  ) : r.consecutive_failures > 0 ? (
                    <Badge
                      variant="outline"
                      className="border-warning/40 text-warning font-mono text-[10px]"
                    >
                      recovering ({r.consecutive_failures})
                    </Badge>
                  ) : (
                    <Badge className="bg-success/15 text-success hover:bg-success/15 font-mono text-[10px]">
                      healthy
                    </Badge>
                  )}
                </div>
              ))}
          </div>
        )}
      </div>

      <div className="flex flex-col gap-3">
        <div>
          <div className="font-mono text-[10px] uppercase tracking-wider text-muted-foreground mb-1.5">
            Routing health
          </div>
          {health ? (
            <dl className="grid grid-cols-2 gap-x-3 gap-y-1 text-[11px] font-mono">
              <dt className="text-muted-foreground">in-flight</dt>
              <dd className="tabular-nums">{health.inflight}</dd>
              <dt className="text-muted-foreground">dispatched</dt>
              <dd className="tabular-nums">{health.total_dispatched}</dd>
              <dt className="text-muted-foreground">429 streak</dt>
              <dd className="tabular-nums">{health.consecutive_429s}</dd>
              <dt className="text-muted-foreground">429 cooldown</dt>
              <dd
                className={
                  "tabular-nums " +
                  (health.is_429_blocked ? "text-destructive" : "")
                }
              >
                {health.is_429_blocked
                  ? `${Math.round(health.blocked_for_s)}s left`
                  : "off"}
              </dd>
            </dl>
          ) : (
            <div className="text-[11px] text-muted-foreground">
              No health data yet (gateway just started, or credential never
              dispatched).
            </div>
          )}
        </div>
      </div>
    </div>
  );
}

function formatDuration(s: number): string {
  if (s < 60) return `${Math.round(s)}s`;
  if (s < 3600) return `${Math.floor(s / 60)}m ${Math.round(s % 60)}s`;
  return `${Math.floor(s / 3600)}h ${Math.floor((s % 3600) / 60)}m`;
}

function formatCount(n: number): string {
  if (n < 1_000) return String(n);
  if (n < 1_000_000) return `${(n / 1_000).toFixed(n < 10_000 ? 1 : 0)}k`;
  return `${(n / 1_000_000).toFixed(1)}M`;
}

/** Live multi-account routing state for one credential. Refreshed every
 *  5s by the parent's `useCredentialsHealth` query: in-flight calls,
 *  429 cooldown, lifetime dispatched. */
function RoutingCell({ health }: { health: CredentialHealth | undefined }) {
  if (!health) {
    return (
      <span className="font-mono text-[10px] text-muted-foreground">
        no data
      </span>
    );
  }
  const dispatched = formatCount(health.total_dispatched);
  return (
    <div className="flex flex-col gap-1 min-w-0">
      {health.is_429_blocked ? (
        <Badge
          variant="outline"
          className="border-destructive/40 bg-destructive/10 text-destructive font-mono text-[10px] gap-1 self-start"
          title={`On 429 cooldown - ${health.consecutive_429s} consecutive rate-limit hit(s)`}
        >
          <Activity className="h-3 w-3" />
          blocked {Math.round(health.blocked_for_s)}s
        </Badge>
      ) : health.inflight > 0 ? (
        <Badge
          variant="outline"
          className="border-primary/30 bg-primary/10 text-primary font-mono text-[10px] gap-1 self-start"
          title="Requests currently in-flight on this credential"
        >
          <Activity className="h-3 w-3 animate-pulse" />
          {health.inflight} in-flight
        </Badge>
      ) : (
        <span className="font-mono text-[10px] text-muted-foreground self-start">
          idle
        </span>
      )}
      <span className="font-mono text-[10px] text-muted-foreground tabular-nums truncate">
        {dispatched} dispatched
        {health.consecutive_429s > 0 && !health.is_429_blocked
          ? ` · ${health.consecutive_429s} retry`
          : ""}
      </span>
    </div>
  );
}

export default function Credentials() {
  const { data, isLoading, error } = useCredentials();
  const providers = useProviders();
  const patch = usePatchCredential();
  const remove = useDeleteCredential();
  const credsHealth = useCredentialsHealth();
  const routes = useRoutes();
  const plans = usePlans();
  const [searchParams, setSearchParams] = useSearchParams();
  const [openNew, setOpenNew] = useState(false);
  const [rotating, setRotating] = useState<CredentialRow | null>(null);
  const [search, setSearch] = useState("");
  const [expanded, setExpanded] = useState<Set<string>>(new Set());
  const queryProvider = searchParams.get("provider") ?? "";

  const healthByCred = new Map<string, CredentialHealth>(
    (credsHealth.data?.rows ?? []).map((h) => [h.cred_id, h]),
  );
  const routesByCred = new Map<string, RouteRow[]>();
  for (const r of routes.data?.rows ?? []) {
    const arr = routesByCred.get(r.credential_id) ?? [];
    arr.push(r);
    routesByCred.set(r.credential_id, arr);
  }
  // Plans that can reach this credential's category. A plan with
  // allowed_categories=null is a catch-all (every credential). A plan
  // with a non-null array only reaches credentials whose `category` is
  // in the list. Credentials with category=null/empty are reachable
  // only by NULL plans (gateway-go SQL: `category = ANY($1::text[])`
  // never matches NULL).
  const plansList: Plan[] = plans.data ?? [];
  const plansForCategory = (cat: string | null | undefined): Plan[] => {
    if (!cat) return plansList.filter((p) => p.allowed_categories == null);
    return plansList.filter(
      (p) => p.allowed_categories == null || p.allowed_categories.includes(cat),
    );
  };

  const toggleExpand = (id: string) => {
    setExpanded((prev) => {
      const next = new Set(prev);
      if (next.has(id)) next.delete(id);
      else next.add(id);
      return next;
    });
  };

  const allCreds = data?.rows ?? [];
  const filteredCreds = (() => {
    const needle = search.trim().toLowerCase();
    if (!needle) return allCreds;
    return allCreds.filter(
      (c) =>
        c.provider_slug.toLowerCase().includes(needle) ||
        c.label.toLowerCase().includes(needle) ||
        (c.status ?? "").toLowerCase().includes(needle) ||
        Object.values(c.masked_fields ?? {})
          .join(" ")
          .toLowerCase()
          .includes(needle),
    );
  })();

  const providerBySlug = new Map(
    (providers.data?.rows ?? []).map((p) => [p.slug, p]),
  );

  // Auto-open the dialog when arriving from /providers?provider=...
  useEffect(() => {
    if (queryProvider && providerBySlug.has(queryProvider)) {
      setOpenNew(true);
    }
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [queryProvider, providers.data?.count]);

  return (
    <PageContainer>
      <SectionHeader
        title="Credentials"
        description="Provider keys and tokens."
        action={
          <Dialog
            open={openNew}
            onOpenChange={(o) => {
              setOpenNew(o);
              if (!o && queryProvider) {
                searchParams.delete("provider");
                setSearchParams(searchParams);
              }
            }}
          >
            <DialogTrigger asChild>
              <Button size="sm">
                <Plus className="mr-1 h-4 w-4" /> Add credential
              </Button>
            </DialogTrigger>
            <DialogContent>
              <DialogHeader>
                <DialogTitle>New credential</DialogTitle>
                <DialogDescription>
                  Store an upstream API key. The tier you pick decides which
                  plans can route through it.
                </DialogDescription>
              </DialogHeader>
              <NewCredentialForm
                onDone={() => {
                  setOpenNew(false);
                  if (queryProvider) {
                    searchParams.delete("provider");
                    setSearchParams(searchParams);
                  }
                }}
                initialProviderSlug={queryProvider}
              />
            </DialogContent>
          </Dialog>
        }
      />

      <Alert>
        <ShieldCheck className="h-4 w-4" />
        <AlertTitle>Encrypted at rest, decrypted only in cache memory</AlertTitle>
        <AlertDescription>
          Each credential is wrapped per row with a unique data key, then
          re-wrapped with the gateway master key (envelope encryption). The
          dashboard receives masked previews only - never the plaintext.
        </AlertDescription>
      </Alert>

      {error ? (
        <div className="surface rounded-lg p-6 text-sm text-destructive">
          Failed to load: {String((error as Error).message)}
        </div>
      ) : isLoading ? (
        <div className="surface rounded-lg p-6 text-sm text-muted-foreground">
          Loading...
        </div>
      ) : (
        <>
        <div className="mt-4 flex items-center gap-2">
          <div className="surface flex flex-1 items-center gap-2 rounded-lg px-3 py-2">
            <Search className="h-3.5 w-3.5 text-muted-foreground" />
            <input
              type="search"
              value={search}
              onChange={(e) => setSearch(e.target.value)}
              placeholder="Search credentials (provider, label, masked value, status)…"
              className="h-6 flex-1 bg-transparent text-sm outline-none placeholder:text-muted-foreground"
            />
            {search && (
              <button
                type="button"
                onClick={() => setSearch("")}
                className="rounded-full p-0.5 text-muted-foreground hover:bg-secondary/40"
                aria-label="Clear search"
              >
                <X className="h-3 w-3" />
              </button>
            )}
          </div>
          <span className="shrink-0 font-mono text-[10px] tabular-nums text-muted-foreground">
            {search ? `${filteredCreds.length}/${allCreds.length}` : `${allCreds.length}`}
          </span>
        </div>
        <TableScroll maxHeight="70vh" className="mt-4">
          <div className="min-w-[1100px]">
          <div className="sticky top-0 z-10 grid grid-cols-[1.1fr_1fr_2fr_0.7fr_1.3fr_auto] items-center gap-3 border-b border-border bg-secondary/95 px-4 py-2.5 font-mono text-[10px] uppercase tracking-wider text-muted-foreground backdrop-blur">
            <div>Provider</div>
            <div>Label</div>
            <div>Masked fields</div>
            <div>Status</div>
            <div className="flex items-center gap-1">
              <Activity className="h-3 w-3" /> Routing
            </div>
            <div className="w-20 text-right">Actions</div>
          </div>
          <div className="divide-y divide-border">
            {filteredCreds.map((c) => (
              <CredentialRowItem
                key={c.id}
                c={c}
                healthByCred={healthByCred}
                routesForCred={routesByCred.get(c.id) ?? []}
                reachablePlans={plansForCategory(c.category)}
                isExpanded={expanded.has(c.id)}
                onToggleExpand={() => toggleExpand(c.id)}
                onPatch={async (body) => {
                  try {
                    await patch.mutateAsync({ id: c.id, ...body });
                  } catch (exc) {
                    toast.error(`Patch failed: ${(exc as Error).message}`);
                    throw exc;
                  }
                }}
                onRotate={() => setRotating(c)}
                onDelete={async () => {
                  if (!confirm(`Delete credential "${c.label}"?`)) return;
                  try {
                    await remove.mutateAsync(c.id);
                    toast.success("Credential deleted");
                  } catch (exc) {
                    toast.error(`Delete failed: ${(exc as Error).message}`);
                  }
                }}
              />
            ))}
            {filteredCreds.length === 0 && (
              <div className="p-8 text-center text-sm text-muted-foreground">
                {allCreds.length === 0
                  ? "No credentials yet. Click \"Add credential\" to onboard a provider."
                  : `No credentials match “${search}”.`}
              </div>
            )}
          </div>
          </div>
        </TableScroll>
        </>
      )}

      <Dialog open={!!rotating} onOpenChange={(o) => !o && setRotating(null)}>
        <DialogContent>
          <DialogHeader>
            <DialogTitle>Rotate credential</DialogTitle>
            <DialogDescription>
              Replace the upstream secret without losing existing routes,
              quota counters, or tier wiring.
            </DialogDescription>
          </DialogHeader>
          {rotating && (
            <RotateForm
              credential={rotating}
              provider={providerBySlug.get(rotating.provider_slug) ?? null}
              onDone={() => setRotating(null)}
            />
          )}
        </DialogContent>
      </Dialog>
    </PageContainer>
  );
}
