import { useMemo, useState } from "react";
import {
  ChevronRight,
  Plus,
  Folder,
  FolderOpen,
  ArrowRight,
  ShieldCheck,
} from "lucide-react";
import {
  Dialog,
  DialogContent,
  DialogDescription,
  DialogFooter,
  DialogHeader,
  DialogTitle,
  DialogTrigger,
} from "@/components/ui/dialog";
import { Button } from "@/components/ui/button";
import { Badge } from "@/components/ui/badge";
import { Input } from "@/components/ui/input";
import { Label } from "@/components/ui/label";
import {
  Select,
  SelectContent,
  SelectItem,
  SelectTrigger,
  SelectValue,
} from "@/components/ui/select";
import { toast } from "sonner";
import {
  useModelsByCategory,
  useProviders,
  useCredentials,
  useWireModelToCategory,
  type CategoryModelsSection,
  type ModelInCategory,
  type WireCategoryResponse,
} from "@/lib/api/config";

/**
 * Grouped view: shows every credential-category as a collapsible
 * section, listing models that have at least one route into the
 * category's credentials. The same alias can list under multiple
 * sections (cross-tier models like a free-and-pro Claude alias).
 *
 * Each section gets an "Add model" CTA that opens the wire-category
 * wizard: pick provider + alias + real_model_id, preview the wiring,
 * commit. Idempotent: re-wiring the same alias under the same
 * category is a no-op.
 */
export function ModelsByCategoryView() {
  const q = useModelsByCategory();

  if (q.isLoading) {
    return (
      <div className="surface mt-4 rounded-xl p-8 text-center text-xs text-muted-foreground">
        Loading models by category…
      </div>
    );
  }
  if (q.error || !q.data) {
    return (
      <div className="surface mt-4 rounded-xl p-8 text-center text-xs text-destructive">
        Failed to load: {String((q.error as Error)?.message ?? "unknown")}
      </div>
    );
  }

  const { categories, uncategorized } = q.data;

  return (
    <div className="mt-4 space-y-3">
      {categories.length === 0 && uncategorized.length === 0 ? (
        <div className="surface rounded-xl p-12 text-center text-xs text-muted-foreground">
          No models yet. Create one in a category to start.
        </div>
      ) : (
        <>
          {categories.map((section) => (
            <CategorySection key={section.slug} section={section} />
          ))}
          {uncategorized.length > 0 && (
            <UncategorizedSection models={uncategorized} />
          )}
        </>
      )}
    </div>
  );
}

function CategorySection({ section }: { section: CategoryModelsSection }) {
  const [open, setOpen] = useState(true);
  const [wizardOpen, setWizardOpen] = useState(false);
  return (
    <section className="surface rounded-xl">
      <header className="flex items-center gap-3 border-b border-border px-4 py-3">
        <button
          type="button"
          onClick={() => setOpen((v) => !v)}
          className="flex items-center gap-2 text-left"
        >
          {open ? (
            <FolderOpen className="h-4 w-4 text-primary" />
          ) : (
            <Folder className="h-4 w-4 text-muted-foreground" />
          )}
          <code className="font-mono text-sm font-semibold">{section.slug}</code>
          <span className="text-sm text-muted-foreground">· {section.name}</span>
        </button>
        <span className="text-xs text-muted-foreground">
          {section.models.length} model{section.models.length === 1 ? "" : "s"}
        </span>
        <div className="flex-1" />
        <Dialog open={wizardOpen} onOpenChange={setWizardOpen}>
          <DialogTrigger asChild>
            <Button size="sm" variant="outline" className="h-7">
              <Plus className="mr-1 h-3.5 w-3.5" /> Add model
            </Button>
          </DialogTrigger>
          <AddModelToCategoryDialog
            categorySlug={section.slug}
            categoryName={section.name}
            onClose={() => setWizardOpen(false)}
          />
        </Dialog>
      </header>
      {open && (
        <div>
          {section.description && (
            <p className="border-b border-border/50 px-4 py-2 text-xs text-muted-foreground">
              {section.description}
            </p>
          )}
          {section.models.length === 0 ? (
            <div className="px-4 py-6 text-center text-xs text-muted-foreground">
              No models routed to this category yet. Click "Add model" to wire one.
            </div>
          ) : (
            <ul className="divide-y divide-border">
              {section.models.map((m) => (
                <ModelRow key={m.alias} m={m} />
              ))}
            </ul>
          )}
        </div>
      )}
    </section>
  );
}

function UncategorizedSection({ models }: { models: ModelInCategory[] }) {
  const [open, setOpen] = useState(false);
  return (
    <section className="surface rounded-xl">
      <header className="flex items-center gap-3 border-b border-border px-4 py-3">
        <button
          type="button"
          onClick={() => setOpen((v) => !v)}
          className="flex items-center gap-2 text-left"
        >
          {open ? (
            <FolderOpen className="h-4 w-4 text-muted-foreground" />
          ) : (
            <Folder className="h-4 w-4 text-muted-foreground" />
          )}
          <code className="font-mono text-sm font-semibold text-muted-foreground">uncategorized</code>
          <span className="text-sm text-muted-foreground">· legacy / catch-all</span>
        </button>
        <span className="text-xs text-muted-foreground">
          {models.length} model{models.length === 1 ? "" : "s"}
        </span>
      </header>
      {open && (
        <div>
          <p className="border-b border-border/50 px-4 py-2 text-xs text-muted-foreground">
            Models whose routes hit credentials with no category, or that have no routes at all.
            Tag those credentials with a category on the Credentials page to move them.
          </p>
          <ul className="divide-y divide-border">
            {models.map((m) => (
              <ModelRow key={m.alias} m={m} />
            ))}
          </ul>
        </div>
      )}
    </section>
  );
}

function ModelRow({ m }: { m: ModelInCategory }) {
  return (
    <li className="grid grid-cols-[1.4fr_1fr_1.4fr_auto_auto] items-center gap-3 px-4 py-2.5 hover:bg-secondary/30">
      <div className="min-w-0">
        <div className="truncate font-mono text-sm">{m.alias}</div>
        <div className="truncate font-mono text-xs text-muted-foreground">
          → {m.real_model_id}
        </div>
      </div>
      <div className="font-mono text-xs text-muted-foreground truncate">
        {m.provider_slug}
      </div>
      <div className="flex flex-wrap items-center gap-1">
        {m.also_in_categories.length > 0 ? (
          <>
            <span className="font-mono text-xs text-muted-foreground">also in:</span>
            {m.also_in_categories.map((cat) => (
              <Badge
                key={cat}
                variant="outline"
                className="border-primary/30 bg-primary/10 text-primary font-mono text-xs"
              >
                {cat}
              </Badge>
            ))}
          </>
        ) : null}
      </div>
      <div className="text-right text-xs text-muted-foreground tabular-nums">
        ${m.cost_per_1k_input_tokens.toFixed(4)} in
        <span className="opacity-50"> · </span>
        ${m.cost_per_1k_output_tokens.toFixed(4)} out
      </div>
      <div className="text-right text-xs text-muted-foreground">
        {m.route_count} route{m.route_count === 1 ? "" : "s"}
      </div>
    </li>
  );
}

// ── Wire-category wizard ────────────────────────────────────────────

function AddModelToCategoryDialog({
  categorySlug,
  categoryName,
  onClose,
}: {
  categorySlug: string;
  categoryName: string;
  onClose: () => void;
}) {
  // Step 1: form. Step 2: preview (dry_run result). Step 3: done.
  const [step, setStep] = useState<"form" | "preview" | "done">("form");

  const providers = useProviders();
  const credentials = useCredentials();
  const wire = useWireModelToCategory();

  const [providerSlug, setProviderSlug] = useState("");
  const [alias, setAlias] = useState("");
  const [realModelId, setRealModelId] = useState("");
  const [costIn, setCostIn] = useState<string>("0");
  const [costOut, setCostOut] = useState<string>("0");
  const [costCacheRead, setCostCacheRead] = useState<string>("0");
  const [costCacheWrite, setCostCacheWrite] = useState<string>("0");
  const [maxContext, setMaxContext] = useState<string>("0");
  const [tokenMultiplier, setTokenMultiplier] = useState<string>("1");

  const [preview, setPreview] = useState<WireCategoryResponse | null>(null);
  const [committed, setCommitted] = useState<WireCategoryResponse | null>(null);

  // Filter providers to ones with at least one active credential in
  // this category. Other providers can't be wired here — operator
  // must first create a credential for them.
  const eligibleProviders = useMemo(() => {
    const credsHere = (credentials.data?.rows ?? []).filter(
      (c) => c.category === categorySlug && c.status === "active",
    );
    const slugs = new Set(credsHere.map((c) => c.provider_slug));
    return (providers.data?.rows ?? []).filter((p) => slugs.has(p.slug));
  }, [providers.data, credentials.data, categorySlug]);

  // Count of creds we'll wire (for the form to show "will create N routes").
  const credCount = useMemo(() => {
    if (!providerSlug) return 0;
    return (credentials.data?.rows ?? []).filter(
      (c) => c.provider_slug === providerSlug && c.category === categorySlug && c.status === "active",
    ).length;
  }, [credentials.data, providerSlug, categorySlug]);

  const valid =
    providerSlug.length > 0 &&
    alias.length > 0 &&
    realModelId.length > 0 &&
    credCount > 0;

  const requestBody = () => ({
    category: categorySlug,
    provider_slug: providerSlug,
    alias,
    real_model_id: realModelId,
    cost_per_1k_input_tokens: parseFloat(costIn) || 0,
    cost_per_1k_output_tokens: parseFloat(costOut) || 0,
    cost_per_1k_cache_read_tokens: parseFloat(costCacheRead) || 0,
    cost_per_1k_cache_write_tokens: parseFloat(costCacheWrite) || 0,
    max_context_tokens: parseInt(maxContext, 10) || 0,
    token_multiplier: parseFloat(tokenMultiplier) || 1,
  });

  const onPreview = async () => {
    try {
      const res = await wire.mutateAsync({ ...requestBody(), dry_run: true });
      setPreview(res);
      setStep("preview");
    } catch (e) {
      toast.error(`Preview failed: ${(e as Error).message}`);
    }
  };

  const onCommit = async () => {
    try {
      const res = await wire.mutateAsync({ ...requestBody(), dry_run: false });
      setCommitted(res);
      setStep("done");
      toast.success(
        res.model_created
          ? `Created ${alias} + ${res.routes_created} routes`
          : `Wired ${res.routes_created} new routes to ${alias}`,
      );
    } catch (e) {
      toast.error(`Commit failed: ${(e as Error).message}`);
    }
  };

  return (
    <DialogContent className="max-w-xl">
      <DialogHeader>
        <DialogTitle>
          Add model to <code className="font-mono">{categorySlug}</code>
          <span className="ml-1 text-sm font-normal text-muted-foreground">· {categoryName}</span>
        </DialogTitle>
        <DialogDescription>
          Creates the model alias (if absent) and wires routes to every active credential currently tagged with this category for the chosen provider. Idempotent: re-running with the same inputs is a no-op.
        </DialogDescription>
      </DialogHeader>

      <WizardStepper step={step} />

      {step === "form" && (
        <div className="space-y-3">
          <div>
            <Label className="text-xs">Provider</Label>
            <Select value={providerSlug} onValueChange={setProviderSlug}>
              <SelectTrigger>
                <SelectValue placeholder="Pick a provider with active credentials in this tier" />
              </SelectTrigger>
              <SelectContent>
                {eligibleProviders.length === 0 ? (
                  <div className="p-2 text-xs text-muted-foreground">
                    No provider has an active credential in category "{categorySlug}". Create one on the Credentials page first.
                  </div>
                ) : (
                  eligibleProviders.map((p) => (
                    <SelectItem key={p.slug} value={p.slug}>
                      {p.name} <span className="opacity-60 font-mono text-xs">{p.slug}</span>
                    </SelectItem>
                  ))
                )}
              </SelectContent>
            </Select>
            {providerSlug && (
              <p className="mt-1 text-xs text-muted-foreground">
                {credCount} active credential{credCount === 1 ? "" : "s"} in this tier will be auto-wired as routes.
              </p>
            )}
          </div>

          <div className="grid grid-cols-2 gap-3">
            <div>
              <Label className="text-xs">Alias (visible to users)</Label>
              <Input
                value={alias}
                onChange={(e) => setAlias(e.target.value)}
                placeholder="claude-sonnet-4-7"
                className="mt-1 font-mono text-sm"
              />
            </div>
            <div>
              <Label className="text-xs">Real model id (upstream)</Label>
              <Input
                value={realModelId}
                onChange={(e) => setRealModelId(e.target.value)}
                placeholder="llama-3.3-70b-versatile"
                className="mt-1 font-mono text-sm"
              />
            </div>
          </div>

          <div className="grid grid-cols-2 gap-3">
            <div>
              <Label className="text-xs">Cost / 1K input tokens (USD)</Label>
              <Input type="number" step="0.0001" value={costIn} onChange={(e) => setCostIn(e.target.value)} className="mt-1 font-mono text-sm" />
            </div>
            <div>
              <Label className="text-xs">Cost / 1K output tokens (USD)</Label>
              <Input type="number" step="0.0001" value={costOut} onChange={(e) => setCostOut(e.target.value)} className="mt-1 font-mono text-sm" />
            </div>
            <div>
              <Label className="text-xs">Cache read / 1K (USD)</Label>
              <Input type="number" step="0.0001" value={costCacheRead} onChange={(e) => setCostCacheRead(e.target.value)} className="mt-1 font-mono text-sm" />
            </div>
            <div>
              <Label className="text-xs">Cache write / 1K (USD)</Label>
              <Input type="number" step="0.0001" value={costCacheWrite} onChange={(e) => setCostCacheWrite(e.target.value)} className="mt-1 font-mono text-sm" />
            </div>
            <div>
              <Label className="text-xs">Max context tokens</Label>
              <Input type="number" value={maxContext} onChange={(e) => setMaxContext(e.target.value)} className="mt-1 font-mono text-sm" />
              <p className="mt-1 text-xs text-muted-foreground">0 = unknown</p>
            </div>
            <div>
              <Label className="text-xs">Token multiplier</Label>
              <Input type="number" step="0.1" value={tokenMultiplier} onChange={(e) => setTokenMultiplier(e.target.value)} className="mt-1 font-mono text-sm" />
              <p className="mt-1 text-xs text-muted-foreground">1× neutral, premium models &gt; 1</p>
            </div>
          </div>

          <DialogFooter>
            <Button variant="ghost" onClick={onClose}>Cancel</Button>
            <Button onClick={onPreview} disabled={!valid || wire.isPending}>
              {wire.isPending ? "Computing…" : "Preview wiring"}
              <ArrowRight className="ml-1 h-3.5 w-3.5" />
            </Button>
          </DialogFooter>
        </div>
      )}

      {step === "preview" && preview && (
        <div className="space-y-3">
          <div className="rounded-md border border-border bg-secondary/30 p-3 text-xs">
            <div className="mb-2 font-semibold">
              {preview.model_existed ? "Model already exists" : `Will create model ${alias}`}
            </div>
            <ul className="space-y-1.5">
              {preview.plan.map((p) => (
                <li
                  key={p.credential_id}
                  className={`flex items-center justify-between gap-3 rounded px-2 py-1.5 ${
                    p.will_create ? "bg-success/10" : "bg-muted/40 opacity-70"
                  }`}
                >
                  <div className="font-mono text-xs">
                    {p.will_create ? (
                      <Badge className="mr-2 bg-success/20 text-success font-mono text-xs">P{p.priority}</Badge>
                    ) : (
                      <Badge variant="outline" className="mr-2 font-mono text-xs">already</Badge>
                    )}
                    {p.credential_label}
                  </div>
                  <span className="font-mono text-xs text-muted-foreground truncate">
                    {p.credential_id.slice(0, 8)}…
                  </span>
                </li>
              ))}
            </ul>
            <div className="mt-2 font-mono text-xs text-muted-foreground">
              {preview.plan.filter((p) => p.will_create).length} new route(s) ·{" "}
              {preview.plan.filter((p) => !p.will_create).length} already wired
            </div>
          </div>

          <DialogFooter>
            <Button variant="ghost" onClick={() => setStep("form")}>Back</Button>
            <Button onClick={onCommit} disabled={wire.isPending}>
              <ShieldCheck className="mr-1 h-3.5 w-3.5" />
              {wire.isPending ? "Wiring…" : "Confirm + wire"}
            </Button>
          </DialogFooter>
        </div>
      )}

      {step === "done" && committed && (
        <div className="space-y-3">
          <div className="rounded-md border border-success/40 bg-success/5 p-4">
            <div className="font-semibold text-success">Wired</div>
            <ul className="mt-2 space-y-1 text-xs">
              <li>Model: {committed.model_created ? "created" : "already existed"}</li>
              <li>Routes created: {committed.routes_created}</li>
              <li>Routes already wired: {committed.routes_existed}</li>
              <li>Category: <code className="font-mono">{committed.category}</code></li>
            </ul>
          </div>
          <DialogFooter>
            <Button onClick={onClose}>Close</Button>
          </DialogFooter>
        </div>
      )}
    </DialogContent>
  );
}

function WizardStepper({ step }: { step: "form" | "preview" | "done" }) {
  const steps = [
    { id: "form", label: "Define" },
    { id: "preview", label: "Preview" },
    { id: "done", label: "Done" },
  ];
  return (
    <div className="flex items-center gap-2">
      {steps.map((s, i) => (
        <div key={s.id} className="flex items-center gap-2">
          <div
            className={`flex h-6 w-6 items-center justify-center rounded-full text-xs font-medium tabular-nums ${
              step === s.id
                ? "bg-foreground text-background"
                : steps.findIndex((x) => x.id === step) > i
                  ? "bg-success/30 text-success"
                  : "bg-muted text-muted-foreground"
            }`}
          >
            {i + 1}
          </div>
          <span className="text-xs font-medium text-muted-foreground">
            {s.label}
          </span>
          {i < steps.length - 1 && (
            <ChevronRight className="h-3 w-3 text-muted-foreground" />
          )}
        </div>
      ))}
    </div>
  );
}
