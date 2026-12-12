import { useMemo, useState } from "react";
import {
  Activity, AlertTriangle, CheckCircle2, Crown, FlaskConical, Pencil, Plus,
  Route as RouteIcon, RotateCcw, Search, Trash2, X, XCircle,
} from "lucide-react";
import { useDiagProbeRoute, useDiagTestRoute, type DiagRouteTestResult } from "@/lib/api/diag";

function RouteProbeButton({ routeId }: { routeId: string }) {
  const probe = useDiagProbeRoute();
  return (
    <Button
      size="icon"
      variant="ghost"
      className="h-7 w-7"
      title="Probe (1-token test call through this route)"
      aria-label="Probe route with 1-token test call"
      disabled={probe.isPending}
      onClick={async () => {
        try {
          const r = await probe.mutateAsync(routeId);
          if (r.ok) {
            toast.success(`Probe OK ${r.provider}/${r.model_alias} ${r.latency_ms}ms`);
          } else {
            toast.error(`Probe failed: ${r.error || "unknown"}`);
          }
        } catch (e) {
          toast.error(`Probe error: ${(e as Error).message}`);
        }
      }}
    >
      <Activity className={`h-3.5 w-3.5 ${probe.isPending ? "animate-pulse" : ""}`} />
    </Button>
  );
}

/**
 * Per-route end-to-end test button. Runs a real tiny LLM call through
 * THE EXACT credential + provider config of this route, including
 * Bedrock SigV4 / Vertex service-account / Azure deployment / Copilot
 * OAuth. Opens a dialog with rich result.
 */
function RouteTestButton({ routeId }: { routeId: string }) {
  const test = useDiagTestRoute();
  const [open, setOpen] = useState(false);
  const [result, setResult] = useState<DiagRouteTestResult | null>(null);

  const onClick = async () => {
    setOpen(true);
    setResult(null);
    try {
      const r = await test.mutateAsync(routeId);
      setResult(r);
    } catch (e) {
      setResult({
        ok: false, route_id: routeId, latency_ms: 0,
        error_class: "client_error",
        error: (e as Error).message,
      });
    }
  };

  return (
    <>
      <Button
        size="icon"
        variant="ghost"
        className="h-7 w-7"
        title="Test (real LLM call through this route - shows full diagnostic)"
        aria-label="Test route with real LLM call"
        disabled={test.isPending}
        onClick={onClick}
      >
        <FlaskConical className={`h-3.5 w-3.5 ${test.isPending ? "animate-pulse" : ""}`} />
      </Button>
      <Dialog open={open} onOpenChange={setOpen}>
        <DialogContent className="max-w-xl">
          <DialogHeader>
            <DialogTitle className="flex items-center gap-2">
              {!result ? (
                <Activity className="h-4 w-4 animate-pulse" />
              ) : result.ok ? (
                <CheckCircle2 className="h-5 w-5 text-emerald-500" />
              ) : (
                <XCircle className="h-5 w-5 text-destructive" />
              )}
              Route test {result?.ok ? "PASSED" : !result ? "running..." : "FAILED"}
            </DialogTitle>
            <DialogDescription>
              One-token round-trip through this route's credential. No quota
              charged.
            </DialogDescription>
          </DialogHeader>
          {!result ? (
            <div className="font-mono text-sm text-muted-foreground">
              Sending 1-token call through this route...
            </div>
          ) : (
            <div className="space-y-3 font-mono text-sm">
              <div className="grid grid-cols-2 gap-2">
                <RouteTestStat label="provider" value={result.provider} />
                <RouteTestStat label="real model" value={result.real_model} />
                <RouteTestStat label="compat" value={result.compat} />
                <RouteTestStat label="latency" value={`${result.latency_ms}ms`} />
              </div>
              {result.ok ? (
                <>
                  <div className="grid grid-cols-3 gap-2">
                    <RouteTestStat label="input tk" value={String(result.input_tokens ?? 0)} />
                    <RouteTestStat label="output tk" value={String(result.output_tokens ?? 0)} />
                    <RouteTestStat label="finish" value={result.finish_reason || "-"} />
                  </div>
                  {result.response_preview && (
                    <div>
                      <div className="mb-1 text-xs uppercase tracking-wider text-muted-foreground">
                        response preview
                      </div>
                      <div className="rounded-md border border-border/40 bg-muted/30 p-3 text-sm">
                        {result.response_preview}
                      </div>
                    </div>
                  )}
                </>
              ) : (
                <div className="space-y-2">
                  <RouteTestStat label="error_class" value={result.error_class} accent="destructive" />
                  {result.http_status != null && (
                    <RouteTestStat label="http_status" value={String(result.http_status)} accent="destructive" />
                  )}
                  <div>
                    <div className="mb-1 text-xs uppercase tracking-wider text-muted-foreground">
                      error
                    </div>
                    <div className="rounded-md border border-destructive/40 bg-destructive/10 p-3 text-xs text-destructive">
                      {result.error}
                    </div>
                  </div>
                </div>
              )}
            </div>
          )}
          <DialogFooter>
            <Button variant="outline" onClick={() => setOpen(false)}>Close</Button>
            <Button onClick={onClick} disabled={test.isPending}>
              <FlaskConical className={`mr-1 h-3 w-3 ${test.isPending ? "animate-pulse" : ""}`} />
              Re-run
            </Button>
          </DialogFooter>
        </DialogContent>
      </Dialog>
    </>
  );
}

function RouteTestStat({
  label, value, accent,
}: { label: string; value?: string; accent?: "destructive" }) {
  return (
    <div className="rounded-md border border-border/30 bg-background/40 p-2">
      <div className="text-[10px] uppercase tracking-wider text-muted-foreground">
        {label}
      </div>
      <div className={`text-sm font-semibold ${accent === "destructive" ? "text-destructive" : ""}`}>
        {value || "-"}
      </div>
    </div>
  );
}
import { PageContainer, SectionHeader } from "@/components/admin/Primitives";
import { Alert, AlertDescription, AlertTitle } from "@/components/ui/alert";
import { Badge } from "@/components/ui/badge";
import { Button } from "@/components/ui/button";
import {
  Dialog, DialogContent, DialogDescription, DialogFooter, DialogHeader, DialogTitle,
} from "@/components/ui/dialog";
import { Input } from "@/components/ui/input";
import { Label } from "@/components/ui/label";
import {
  Select, SelectContent, SelectItem, SelectTrigger, SelectValue,
} from "@/components/ui/select";
import { toast } from "sonner";
import {
  RouteRow,
  useCreateRoute,
  useCredentials,
  useDeleteRoute,
  useModels,
  usePatchRoute,
  useProviders,
  usePromoteRoute,
  useRoutes,
  useUnblockRoute,
} from "@/lib/api/config";

function HealthBadge({ row }: { row: RouteRow }) {
  if (row.is_blocked) {
    return (
      <Badge
        variant="outline"
        className="border-destructive/40 text-destructive text-[10px]"
        title={row.last_error || "Marked unhealthy by recent failures"}
      >
        <AlertTriangle className="h-3 w-3 mr-1" />
        blocked
      </Badge>
    );
  }
  if (row.consecutive_failures > 0) {
    return (
      <Badge
        variant="outline"
        className="border-warning/40 text-warning text-[10px]"
        title={row.last_error || "Recent failure(s) - retrying"}
      >
        recovering ({row.consecutive_failures})
      </Badge>
    );
  }
  return (
    <Badge className="bg-success/15 text-success hover:bg-success/15 text-[10px]">
      healthy
    </Badge>
  );
}

function AddRouteDialog({
  modelAlias,
  modelProviderSlug,
  modelRealId,
  takenPriorities,
  onClose,
  open,
}: {
  modelAlias: string;
  modelProviderSlug: string;
  modelRealId: string;
  takenPriorities: Set<number>;
  onClose: () => void;
  open: boolean;
}) {
  const credentials = useCredentials();
  const providers = useProviders();
  const create = useCreateRoute();

  // Default the provider to the alias's metadata provider, but the
  // operator can swap it for a totally different one (cross-provider
  // routing). The credential dropdown is filtered to whichever provider
  // is selected, so a wrong combination is impossible from the UI.
  const [providerSlug, setProviderSlug] = useState(modelProviderSlug);
  const [credentialId, setCredentialId] = useState("");
  const [realModelId, setRealModelId] = useState(modelRealId);
  const [priority, setPriority] = useState(() => {
    let p = 0;
    while (takenPriorities.has(p)) p++;
    return p;
  });

  const eligibleCreds = useMemo(
    () => (credentials.data?.rows ?? []).filter(
      (c) => c.provider_slug === providerSlug && c.status === "active",
    ),
    [credentials.data, providerSlug],
  );

  const isCrossProvider = providerSlug !== modelProviderSlug;
  const providerOptions = (providers.data?.rows ?? []).filter(
    (p) => !p.archived_at && p.configured,
  );

  return (
    <Dialog open={open} onOpenChange={(o) => !o && onClose()}>
      <DialogContent className="max-w-md">
        <DialogHeader>
          <DialogTitle>Add route for {modelAlias}</DialogTitle>
          <DialogDescription>
            Wire a credential to this alias. Lower priority = preferred.
          </DialogDescription>
        </DialogHeader>
        <div className="grid gap-4">
          <div className="text-xs text-muted-foreground">
            Each route owns its own provider and credential. Pick a different
            provider to fall over to a totally different upstream when the
            primary fails. The dispatcher walks routes in ascending priority
            and picks the first healthy one.
          </div>

          <div>
            <Label className="text-xs">Provider</Label>
            <Select
              value={providerSlug}
              onValueChange={(v) => {
                setProviderSlug(v);
                setCredentialId("");
              }}
            >
              <SelectTrigger>
                <SelectValue />
              </SelectTrigger>
              <SelectContent>
                {providerOptions.map((p) => (
                  <SelectItem key={p.slug} value={p.slug}>
                    {p.name}{" "}
                    <span className="opacity-60 font-mono text-[10px]">
                      {p.slug}
                    </span>
                  </SelectItem>
                ))}
              </SelectContent>
            </Select>
            {isCrossProvider && (
              <div className="text-[11px] text-warning mt-1">
                Cross-provider route - the alias normally targets{" "}
                <code className="font-mono">{modelProviderSlug}</code>.
              </div>
            )}
          </div>

          <div>
            <Label className="text-xs">Credential</Label>
            <Select value={credentialId} onValueChange={setCredentialId}>
              <SelectTrigger>
                <SelectValue placeholder="Pick a credential" />
              </SelectTrigger>
              <SelectContent>
                {eligibleCreds.map((c) => (
                  <SelectItem key={c.id} value={c.id}>
                    {c.label}{" "}
                    <span className="opacity-60">{c.masked_value}</span>
                  </SelectItem>
                ))}
                {eligibleCreds.length === 0 && (
                  <SelectItem disabled value="_none">
                    No active credentials for {providerSlug}
                  </SelectItem>
                )}
              </SelectContent>
            </Select>
          </div>

          <div>
            <Label className="text-xs">
              Upstream model id{" "}
              <span className="opacity-60">
                (the real id sent to the provider; defaults to the alias's
                model)
              </span>
            </Label>
            <Input
              value={realModelId}
              onChange={(e) => setRealModelId(e.target.value)}
              placeholder={modelRealId}
              className="font-mono text-sm"
            />
          </div>

          <div>
            <Label className="text-xs">
              Priority{" "}
              <span className="opacity-60">
                (lower = tried first; 0 is primary)
              </span>
            </Label>
            <Select
              value={String(priority)}
              onValueChange={(v) => setPriority(parseInt(v, 10))}
            >
              <SelectTrigger>
                <SelectValue />
              </SelectTrigger>
              <SelectContent>
                {[0, 1, 2, 3, 4, 5].map((p) => (
                  <SelectItem
                    key={p} value={String(p)}
                    disabled={takenPriorities.has(p)}
                  >
                    {p === 0 ? `${p} (primary)` : `${p} (fallback)`}
                    {takenPriorities.has(p) ? " - taken" : ""}
                  </SelectItem>
                ))}
              </SelectContent>
            </Select>
          </div>

          <DialogFooter>
            <Button
              disabled={!credentialId || create.isPending}
              onClick={async () => {
                try {
                  await create.mutateAsync({
                    model_alias: modelAlias,
                    credential_id: credentialId,
                    priority,
                    provider_slug: providerSlug,
                    real_model_id: realModelId || undefined,
                  });
                  toast.success(
                    isCrossProvider
                      ? `Cross-provider route added (${providerSlug})`
                      : "Route added",
                  );
                  onClose();
                } catch (exc) {
                  toast.error(`Add failed: ${(exc as Error).message}`);
                }
              }}
            >
              {create.isPending ? "Saving..." : "Add route"}
            </Button>
          </DialogFooter>
        </div>
      </DialogContent>
    </Dialog>
  );
}

function EditRouteDialog({
  route,
  modelProviderSlug,
  takenPriorities,
  onClose,
  open,
}: {
  route: RouteRow;
  modelProviderSlug: string;
  /** Priorities already used by other routes for this alias (excluding
   *  the route being edited). The selector greys these out so an edit
   *  can never collide. */
  takenPriorities: Set<number>;
  onClose: () => void;
  open: boolean;
}) {
  const credentials = useCredentials();
  const providers = useProviders();
  const patch = usePatchRoute();

  const [providerSlug, setProviderSlug] = useState(route.provider_slug);
  const [credentialId, setCredentialId] = useState(route.credential_id);
  const [realModelId, setRealModelId] = useState(route.real_model_id);
  const [priority, setPriority] = useState(route.priority);

  const eligibleCreds = useMemo(
    () => (credentials.data?.rows ?? []).filter(
      (c) => c.provider_slug === providerSlug && c.status === "active",
    ),
    [credentials.data, providerSlug],
  );

  const isCrossProvider = providerSlug !== modelProviderSlug;
  const providerOptions = (providers.data?.rows ?? []).filter(
    (p) => !p.archived_at && p.configured,
  );

  const dirty =
    providerSlug !== route.provider_slug ||
    credentialId !== route.credential_id ||
    realModelId !== route.real_model_id ||
    priority !== route.priority;

  return (
    <Dialog open={open} onOpenChange={(o) => !o && onClose()}>
      <DialogContent className="max-w-md">
        <DialogHeader>
          <DialogTitle>Edit route for {route.model_alias}</DialogTitle>
          <DialogDescription>
            Provider override, real model id and priority for this route.
          </DialogDescription>
        </DialogHeader>
        <div className="grid gap-4">
          <div className="text-xs text-muted-foreground">
            Change priority, swap to a different credential, or override the
            upstream model id. Saves are atomic; in-flight calls finish on
            the old config.
          </div>

          <div>
            <Label className="text-xs">Provider</Label>
            <Select
              value={providerSlug}
              onValueChange={(v) => {
                setProviderSlug(v);
                if (v !== route.provider_slug) {
                  setCredentialId("");
                }
              }}
            >
              <SelectTrigger>
                <SelectValue />
              </SelectTrigger>
              <SelectContent>
                {providerOptions.map((p) => (
                  <SelectItem key={p.slug} value={p.slug}>
                    {p.name}{" "}
                    <span className="opacity-60 font-mono text-[10px]">
                      {p.slug}
                    </span>
                  </SelectItem>
                ))}
              </SelectContent>
            </Select>
            {isCrossProvider && (
              <div className="text-[11px] text-warning mt-1">
                Cross-provider route - the alias normally targets{" "}
                <code className="font-mono">{modelProviderSlug}</code>.
              </div>
            )}
          </div>

          <div>
            <Label className="text-xs">Credential</Label>
            <Select value={credentialId} onValueChange={setCredentialId}>
              <SelectTrigger>
                <SelectValue placeholder="Pick a credential" />
              </SelectTrigger>
              <SelectContent>
                {eligibleCreds.map((c) => (
                  <SelectItem key={c.id} value={c.id}>
                    {c.label}{" "}
                    <span className="opacity-60">{c.masked_value}</span>
                  </SelectItem>
                ))}
                {eligibleCreds.length === 0 && (
                  <SelectItem disabled value="_none">
                    No active credentials for {providerSlug}
                  </SelectItem>
                )}
              </SelectContent>
            </Select>
          </div>

          <div>
            <Label className="text-xs">Upstream model id</Label>
            <Input
              value={realModelId}
              onChange={(e) => setRealModelId(e.target.value)}
              className="font-mono text-sm"
            />
          </div>

          <div>
            <Label className="text-xs">Priority</Label>
            <Select
              value={String(priority)}
              onValueChange={(v) => setPriority(parseInt(v, 10))}
            >
              <SelectTrigger>
                <SelectValue />
              </SelectTrigger>
              <SelectContent>
                {[0, 1, 2, 3, 4, 5].map((p) => (
                  <SelectItem
                    key={p}
                    value={String(p)}
                    disabled={takenPriorities.has(p)}
                  >
                    {p === 0 ? `${p} (primary)` : `${p} (fallback)`}
                    {takenPriorities.has(p) ? " - taken" : ""}
                  </SelectItem>
                ))}
              </SelectContent>
            </Select>
          </div>

          <DialogFooter>
            <Button
              variant="outline"
              onClick={onClose}
              disabled={patch.isPending}
            >
              Cancel
            </Button>
            <Button
              disabled={!dirty || !credentialId || patch.isPending}
              onClick={async () => {
                try {
                  await patch.mutateAsync({
                    id: route.id,
                    credential_id:
                      credentialId !== route.credential_id
                        ? credentialId
                        : undefined,
                    priority:
                      priority !== route.priority ? priority : undefined,
                    provider_slug:
                      providerSlug !== route.provider_slug
                        ? providerSlug
                        : undefined,
                    real_model_id:
                      realModelId !== route.real_model_id
                        ? realModelId
                        : undefined,
                  });
                  toast.success("Route updated");
                  onClose();
                } catch (exc) {
                  toast.error(`Update failed: ${(exc as Error).message}`);
                }
              }}
            >
              {patch.isPending ? "Saving..." : "Save changes"}
            </Button>
          </DialogFooter>
        </div>
      </DialogContent>
    </Dialog>
  );
}

export default function Routing() {
  const models = useModels();
  const providers = useProviders();
  const credentials = useCredentials();
  const routes = useRoutes();
  const promote = usePromoteRoute();
  const remove = useDeleteRoute();
  const unblock = useUnblockRoute();
  const [addingFor, setAddingFor] = useState<{
    alias: string;
    providerSlug: string;
    realModelId: string;
  } | null>(null);
  const [editingRoute, setEditingRoute] = useState<{
    route: RouteRow;
    modelProviderSlug: string;
  } | null>(null);
  const [search, setSearch] = useState("");

  const isLoading =
    models.isLoading || providers.isLoading || credentials.isLoading || routes.isLoading;
  const error = models.error || providers.error || credentials.error || routes.error;

  // Group routes by alias.
  const routesByAlias = new Map<string, RouteRow[]>();
  for (const r of routes.data?.rows ?? []) {
    const arr = routesByAlias.get(r.model_alias) ?? [];
    arr.push(r);
    routesByAlias.set(r.model_alias, arr);
  }

  const allModels = models.data?.rows ?? [];
  const filteredModels = useMemo(() => {
    const needle = search.trim().toLowerCase();
    if (!needle) return allModels;
    return allModels.filter((m) => {
      if (m.alias.toLowerCase().includes(needle)) return true;
      if (m.provider_slug.toLowerCase().includes(needle)) return true;
      if (m.real_model_id.toLowerCase().includes(needle)) return true;
      const rs = routesByAlias.get(m.alias) ?? [];
      return rs.some(
        (r) =>
          r.credential_label.toLowerCase().includes(needle) ||
          r.provider_slug.toLowerCase().includes(needle) ||
          r.real_model_id.toLowerCase().includes(needle) ||
          String(r.priority).includes(needle),
      );
    });
  }, [allModels, routesByAlias, search]);

  return (
    <PageContainer>
      <SectionHeader
        title="Routing"
        description="Routes per model, in priority order."
      />

      <Alert>
        <RouteIcon className="h-4 w-4" />
        <AlertTitle>Failover happens automatically</AlertTitle>
        <AlertDescription>
          A route marked <Badge variant="outline" className="text-[10px] mx-1">blocked</Badge>
          has 3+ consecutive failures and is on cooldown. The background prober
          probes it every 30 seconds with a 1-token call and clears the block
          when it recovers. No manual intervention needed.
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
          <div className="relative mt-4">
            <Search className="absolute left-3 top-1/2 -translate-y-1/2 h-4 w-4 text-muted-foreground" />
            <Input
              type="search"
              placeholder="Search by alias, provider, real model id, credential label, priority..."
              value={search}
              onChange={(e) => setSearch(e.target.value)}
              className="pl-9 pr-9"
            />
            {search && (
              <button
                type="button"
                onClick={() => setSearch("")}
                className="absolute right-3 top-1/2 -translate-y-1/2 text-muted-foreground hover:text-foreground"
                aria-label="Clear search"
              >
                <X className="h-4 w-4" />
              </button>
            )}
            <span className="absolute right-10 top-1/2 -translate-y-1/2 font-mono text-[10px] tabular-nums text-muted-foreground">
              {search ? `${filteredModels.length}/${allModels.length}` : `${allModels.length}`}
            </span>
          </div>

          {filteredModels.length === 0 ? (
            <div className="surface mt-4 rounded-lg p-6 text-sm text-muted-foreground">
              {allModels.length === 0
                ? "No models configured yet. Add one on the Models page."
                : `No model or route matches "${search}".`}
            </div>
          ) : (
            <div className="mt-4 grid gap-3">
              {filteredModels.map((m) => {
            const modelRoutes = (routesByAlias.get(m.alias) ?? []).sort(
              (a, b) => a.priority - b.priority,
            );
            const takenPriorities = new Set(modelRoutes.map((r) => r.priority));
            return (
              <div key={m.alias} className="surface rounded-lg overflow-hidden">
                <div className="flex items-center gap-3 px-4 py-3 border-b border-border bg-secondary/30">
                  <div className="min-w-0 flex-1">
                    <code className="font-mono text-sm font-medium">
                      {m.alias}
                    </code>
                    <span className="ml-2 text-[11px] uppercase tracking-wider text-muted-foreground">
                      → {m.provider_slug} · {m.real_model_id}
                    </span>
                  </div>
                  <Button
                    size="sm"
                    variant="outline"
                    onClick={() =>
                      setAddingFor({
                        alias: m.alias,
                        providerSlug: m.provider_slug,
                        realModelId: m.real_model_id,
                      })
                    }
                  >
                    <Plus className="h-3.5 w-3.5 mr-1" /> Add route
                  </Button>
                </div>
                {modelRoutes.length === 0 ? (
                  <div className="px-4 py-3 text-xs text-muted-foreground">
                    No explicit route. Dispatcher will fall back to the
                    provider's most recent active credential, or to the
                    legacy env var if neither exists.
                  </div>
                ) : (
                  <div className="divide-y divide-border">
                    {modelRoutes.map((r) => {
                      const isCross = r.provider_slug !== m.provider_slug;
                      return (
                        <div
                          key={r.id}
                          className="grid grid-cols-[auto_1fr_auto_auto_auto_auto] items-center gap-3 px-4 py-2.5"
                        >
                          <Badge
                            variant={r.priority === 0 ? "default" : "outline"}
                            className="font-mono text-[10px] w-20 justify-center"
                          >
                            {r.priority === 0 ? "PRIMARY" : `P${r.priority}`}
                          </Badge>
                          <div className="min-w-0">
                            <div className="text-sm flex items-center gap-2">
                              {r.credential_label}
                              {isCross && (
                                <Badge
                                  variant="outline"
                                  className="text-[10px] border-warning/40 text-warning"
                                  title={`Cross-provider: alias targets ${m.provider_slug} but this route hits ${r.provider_slug}`}
                                >
                                  cross-provider
                                </Badge>
                              )}
                            </div>
                            <div className="text-[11px] text-muted-foreground font-mono">
                              {r.provider_slug} · {r.real_model_id}
                            </div>
                          </div>
                          <HealthBadge row={r} />
                          {r.is_blocked && (
                            <Button
                              size="sm"
                              variant="outline"
                              className="h-7 text-xs border-warning/50 text-warning hover:bg-warning/10"
                              disabled={unblock.isPending}
                              title="Force the credential back online ahead of cooldown. Block state is per-credential, so every route on this credential is affected."
                              onClick={async () => {
                                try {
                                  await unblock.mutateAsync(r.id);
                                  toast.success(
                                    `Unblocked ${r.credential_label ?? r.provider_slug}`,
                                  );
                                } catch (exc) {
                                  toast.error(
                                    `Unblock failed: ${(exc as Error).message}`,
                                  );
                                }
                              }}
                            >
                              <RotateCcw className="h-3.5 w-3.5 mr-1" />
                              Unblock now
                            </Button>
                          )}
                          <RouteProbeButton routeId={r.id} />
                          <RouteTestButton routeId={r.id} />
                          <Button
                            size="icon"
                            variant="ghost"
                            className="h-7 w-7"
                            title="Edit route (priority, credential, upstream id)"
                            aria-label={`Edit route P${r.priority} (${r.credential_label} on ${r.provider_slug})`}
                            onClick={() =>
                              setEditingRoute({
                                route: r,
                                modelProviderSlug: m.provider_slug,
                              })
                            }
                          >
                            <Pencil className="h-3.5 w-3.5" />
                          </Button>
                          <Button
                            size="sm"
                            variant="outline"
                            className="h-7 text-xs"
                            disabled={r.priority === 0 || promote.isPending}
                            title="Make this route the primary (priority 0)"
                            onClick={async () => {
                              try {
                                await promote.mutateAsync({ id: r.id });
                                toast.success(
                                  `Primary swapped to ${r.provider_slug}`,
                                );
                              } catch (exc) {
                                toast.error(
                                  `Promote failed: ${(exc as Error).message}`,
                                );
                              }
                            }}
                          >
                            <Crown className="h-3.5 w-3.5 mr-1" />
                            Make primary
                          </Button>
                          <Button
                            size="icon"
                            variant="ghost"
                            className="h-7 w-7 text-destructive hover:text-destructive"
                            aria-label={`Delete route P${r.priority} (${r.credential_label} on ${r.provider_slug})`}
                            title={`Delete route P${r.priority}`}
                            onClick={async () => {
                              if (
                                !confirm(
                                  `Delete route P${r.priority} (${r.credential_label} on ${r.provider_slug})?`,
                                )
                              )
                                return;
                              try {
                                await remove.mutateAsync(r.id);
                                toast.success("Route removed");
                              } catch (exc) {
                                toast.error(
                                  `Delete failed: ${(exc as Error).message}`,
                                );
                              }
                            }}
                          >
                            <Trash2 className="h-3.5 w-3.5" />
                          </Button>
                        </div>
                      );
                    })}
                  </div>
                )}
              </div>
            );
          })}
            </div>
          )}
        </>
      )}

      {addingFor && (
        <AddRouteDialog
          modelAlias={addingFor.alias}
          modelProviderSlug={addingFor.providerSlug}
          modelRealId={addingFor.realModelId}
          takenPriorities={
            new Set((routesByAlias.get(addingFor.alias) ?? []).map((r) => r.priority))
          }
          onClose={() => setAddingFor(null)}
          open={!!addingFor}
        />
      )}

      {editingRoute && (
        <EditRouteDialog
          route={editingRoute.route}
          modelProviderSlug={editingRoute.modelProviderSlug}
          takenPriorities={
            new Set(
              (routesByAlias.get(editingRoute.route.model_alias) ?? [])
                .filter((r) => r.id !== editingRoute.route.id)
                .map((r) => r.priority),
            )
          }
          onClose={() => setEditingRoute(null)}
          open={!!editingRoute}
        />
      )}
    </PageContainer>
  );
}
