import { useEffect, useMemo, useState } from "react";
import { useSearchParams } from "react-router-dom";
import { Archive, ArchiveRestore, ChevronDown, ChevronRight, Group, Layers, List, Pencil, Plus, Search, Trash2, X, FileText } from "lucide-react";
import { PageContainer, SectionHeader } from "@/components/admin/Primitives";
import { ExportButton } from "@/components/admin/ExportButton";
import { Alert, AlertDescription, AlertTitle } from "@/components/ui/alert";
import { Badge } from "@/components/ui/badge";
import { Button } from "@/components/ui/button";
import {
  Dialog, DialogContent, DialogDescription, DialogFooter, DialogHeader, DialogTitle, DialogTrigger,
} from "@/components/ui/dialog";
import { Input } from "@/components/ui/input";
import { Textarea } from "@/components/ui/textarea";
import { Label } from "@/components/ui/label";
import {
  Select, SelectContent, SelectItem, SelectTrigger, SelectValue,
} from "@/components/ui/select";
import { Switch } from "@/components/ui/switch";
import { TableScroll } from "@/components/ui/table-scroll";
import { toast } from "sonner";
import {
  MODEL_KIND_OPTIONS,
  ModelInput,
  ModelKind,
  ModelRow,
  PricingSource,
  ReasoningType,
  useArchiveModel,
  useCreateModel,
  useHardDeleteModel,
  useModels,
  useUnarchiveModel,
  useProviders,
  useUpdateModel,
  useUpstreamModels,
} from "@/lib/api/config";
import { useDiagPreviewModel, type DiagPreviewModelResult } from "@/lib/api/diag";
import { PriceAlertsBanner, PriceCheckButton } from "@/components/admin/PriceCheck";
import { PriceTiersEditor } from "@/components/admin/PriceTiersEditor";
import { ModelsByCategoryView } from "@/components/admin/ModelsByCategoryView";

const blank: ModelInput = {
  alias: "",
  provider_slug: "",
  real_model_id: "",
  kind: "chat",
  cost_per_1k_input_tokens: 0,
  cost_per_1k_output_tokens: 0,
  cost_per_1k_cache_read_tokens: 0,
  cost_per_1k_cache_write_tokens: 0,
  cost_per_minute_audio: 0,
  token_multiplier: 1,
  pricing_source: "auto",
  markup_percent: null,
  price_tiers: [],
  cost_per_web_search: 0,
  cost_per_image: 0,
  max_context_tokens: null,
  max_output_tokens: null,
  is_custom: false,
  description: "",
  supports_reasoning: false,
  reasoning_type: "none",
  reasoning_levels: [],
};

/** Humanise the `reason` strings the gateway returns when it can't list a
 *  provider's upstream catalogue. Falls back to the raw value so we still
 *  see new reasons added server-side without a dashboard rebuild. */
function humanizeUpstreamReason(reason: string): string {
  const map: Record<string, string> = {
    no_active_credential: "Add a credential for this provider first",
    no_api_key: "Credential has no API key",
    no_base_url: "Provider has no base URL configured",
    credential_unreadable: "Credential exists but could not be decrypted",
    no_url: "Provider URL could not be built",
    non_json: "Provider returned a non-JSON catalogue",
    unexpected_shape: "Provider catalogue shape not recognised",
    bedrock_uses_sigv4: "Bedrock uses AWS SigV4 — listing not supported here",
    vertex_uses_sa_json: "Vertex AI needs a Service Account JSON, not an API key",
    azure_per_deployment: "Azure exposes models per deployment, not via /models",
  };
  if (map[reason]) return map[reason];
  if (reason.startsWith("upstream_auth_failed_")) {
    return `Provider rejected the credential (${reason.replace("upstream_auth_failed_", "HTTP ")})`;
  }
  if (reason.startsWith("unknown_compat:")) {
    return `Compat mode "${reason.slice("unknown_compat:".length)}" not implemented`;
  }
  return `Live model list unavailable (${reason})`;
}

/** Color hint per modality — used by the Badge in the list. Matches
 *  the Tailwind palette via inline class. */
const KIND_BADGE_CLASS: Record<ModelKind, string> = {
  chat: "bg-blue-500/15 text-blue-600 dark:text-blue-300 border-blue-500/30",
  audio: "bg-amber-500/15 text-amber-600 dark:text-amber-300 border-amber-500/30",
  image: "bg-pink-500/15 text-pink-600 dark:text-pink-300 border-pink-500/30",
  video: "bg-purple-500/15 text-purple-600 dark:text-purple-300 border-purple-500/30",
  realtime: "bg-emerald-500/15 text-emerald-600 dark:text-emerald-300 border-emerald-500/30",
  embedding: "bg-slate-500/15 text-slate-600 dark:text-slate-300 border-slate-500/30",
};

const fmtCost = (perK: number) => (perK === 0 ? "—" : `$${perK.toFixed(4)}/1k`);
const fmtAudioCost = (perMin: number) =>
  perMin === 0 ? "—" : `$${perMin.toFixed(5)}/min`;
const fmtMult = (mult: number) =>
  !mult || mult === 1 ? "1×" : `${Number(mult).toFixed(mult % 1 === 0 ? 0 : 2)}×`;

const fmtCtx = (n: number | null) => {
  if (n == null) return "—";
  if (n >= 1_000_000) return `${(n / 1_000_000).toFixed(1)}M`;
  if (n >= 1000) return `${Math.round(n / 1000)}K`;
  return `${n}`;
};

function ModelForm({
  initial,
  onSubmit,
  submitLabel,
  isEdit = false,
}: {
  initial: ModelInput;
  onSubmit: (m: ModelInput) => Promise<void> | void;
  submitLabel: string;
  isEdit?: boolean;
}) {
  const providers = useProviders();
  const preview = useDiagPreviewModel();
  const [form, setForm] = useState<ModelInput>(initial);
  const [busy, setBusy] = useState(false);
  const [previewResult, setPreviewResult] = useState<DiagPreviewModelResult | null>(null);
  const [testMessage, setTestMessage] = useState("Reply exactly OK");
  const set = <K extends keyof ModelInput>(k: K, v: ModelInput[K]) =>
    setForm((f) => ({ ...f, [k]: v }));

  // Live upstream models for the chosen provider - drives the
  // datalist autocomplete on the "Real model id" input. Fires only
  // when a provider is picked; cached 5 min.
  const upstream = useUpstreamModels(form.provider_slug || null, true);
  const datalistId = `upstream-models-${form.provider_slug || "none"}`;

  return (
    <div className="grid gap-4">
      <div className="grid grid-cols-2 gap-3">
        <div>
          <Label className="text-xs">Alias (what the API caller sends)</Label>
          <Input
            value={form.alias}
            disabled={isEdit}
            onChange={(e) => set("alias", e.target.value)}
            placeholder="my-model"
            className="font-mono"
          />
        </div>
        <div>
          <Label className="text-xs">Provider</Label>
          <Select
            value={form.provider_slug}
            onValueChange={(v) => set("provider_slug", v)}
          >
            <SelectTrigger>
              <SelectValue placeholder="Pick a provider" />
            </SelectTrigger>
            <SelectContent>
              {(providers.data?.rows ?? []).map((p) => (
                <SelectItem key={p.slug} value={p.slug}>
                  {p.name} ({p.slug})
                </SelectItem>
              ))}
            </SelectContent>
          </Select>
        </div>
      </div>
      <div>
        <Label className="text-xs">Modality (kind)</Label>
        <Select
          value={form.kind ?? "chat"}
          onValueChange={(v) => set("kind", v as ModelKind)}
        >
          <SelectTrigger>
            <SelectValue placeholder="Pick a modality" />
          </SelectTrigger>
          <SelectContent>
            {MODEL_KIND_OPTIONS.map((opt) => (
              <SelectItem key={opt.value} value={opt.value}>
                <span className="font-mono text-[12px]">{opt.value}</span>
                <span className="ml-2 text-muted-foreground text-[11px]">
                  — {opt.help}
                </span>
              </SelectItem>
            ))}
          </SelectContent>
        </Select>
      </div>
      <div>
        <Label className="text-xs">Real model id (what we send upstream)</Label>
        <Input
          value={form.real_model_id}
          onChange={(e) => set("real_model_id", e.target.value)}
          placeholder={
            upstream.isLoading
              ? "Loading models from provider…"
              : upstream.data?.rows?.length
                ? `Pick from ${upstream.data.rows.length} available, or type your own`
                : "claude-sonnet-4-20250514"
          }
          list={datalistId}
          className="font-mono"
        />
        <datalist id={datalistId}>
          {Array.from(
            new Map(
              (upstream.data?.rows ?? []).map((m) => [m.id, m]),
            ).values(),
          ).map((m) => (
            <option key={m.id} value={m.id}>
              {m.display_name && m.display_name !== m.id ? m.display_name : ""}
            </option>
          ))}
        </datalist>
        {upstream.data?.rows && upstream.data.rows.length > 0 && (
          <p className="mt-1 text-[10px] text-muted-foreground">
            {upstream.data.rows.length} model
            {upstream.data.rows.length !== 1 && "s"} available from{" "}
            <span className="font-mono">{form.provider_slug}</span> · click the
            input to autocomplete
          </p>
        )}
        {upstream.data && !upstream.data.rows?.length && upstream.data.reason && (
          <p className="mt-1 text-[10px] text-muted-foreground">
            {humanizeUpstreamReason(upstream.data.reason)} · type the model id
            manually
          </p>
        )}
      </div>
      <div className="grid grid-cols-2 gap-3">
        <div>
          <Label className="text-xs">$/1k input tokens</Label>
          <Input
            type="number"
            step="0.0001"
            value={form.cost_per_1k_input_tokens ?? 0}
            onChange={(e) =>
              set("cost_per_1k_input_tokens", Number(e.target.value || 0))
            }
            className="font-mono"
          />
        </div>
        <div>
          <Label className="text-xs">$/1k output tokens</Label>
          <Input
            type="number"
            step="0.0001"
            value={form.cost_per_1k_output_tokens ?? 0}
            onChange={(e) =>
              set("cost_per_1k_output_tokens", Number(e.target.value || 0))
            }
            className="font-mono"
          />
        </div>
      </div>
      <div className="grid grid-cols-2 gap-3">
        <div>
          <Label className="text-xs">
            $/1k cache read tokens
            <span className="ml-1 text-muted-foreground">
              (0 = not charged)
            </span>
          </Label>
          <Input
            type="number"
            step="0.0001"
            value={form.cost_per_1k_cache_read_tokens ?? 0}
            onChange={(e) =>
              set(
                "cost_per_1k_cache_read_tokens",
                Number(e.target.value || 0),
              )
            }
            className="font-mono"
          />
        </div>
        <div>
          <Label className="text-xs">
            $/1k cache write tokens
            <span className="ml-1 text-muted-foreground">
              (0 = not charged)
            </span>
          </Label>
          <Input
            type="number"
            step="0.0001"
            value={form.cost_per_1k_cache_write_tokens ?? 0}
            onChange={(e) =>
              set(
                "cost_per_1k_cache_write_tokens",
                Number(e.target.value || 0),
              )
            }
            className="font-mono"
          />
        </div>
      </div>
      <div>
        <Label className="text-xs">
          $ per minute of audio or video
          <span className="ml-1 text-muted-foreground">
            (speech-to-text, video generation; 0 for chat models)
          </span>
        </Label>
        <Input
          type="number"
          step="0.00001"
          value={form.cost_per_minute_audio ?? 0}
          onChange={(e) =>
            set("cost_per_minute_audio", Number(e.target.value || 0))
          }
          className="font-mono"
          placeholder="0.006 = OpenAI whisper-1 / 0.00185 = Groq whisper-large-v3"
        />
      </div>
      <div>
        <Label className="text-xs">
          Cost source
          <span className="ml-1 text-muted-foreground">(what a call costs you)</span>
        </Label>
        <Select
          value={form.pricing_source ?? "auto"}
          onValueChange={(v) => set("pricing_source", v as PricingSource)}
        >
          <SelectTrigger className="font-mono"><SelectValue /></SelectTrigger>
          <SelectContent>
            <SelectItem value="auto">What the provider charged, else these prices</SelectItem>
            <SelectItem value="price_list">Always these prices</SelectItem>
          </SelectContent>
        </Select>
      </div>
      <div className="grid grid-cols-2 gap-3">
        <div>
          <Label className="text-xs">
            Margin %
            <span className="ml-1 text-muted-foreground">(empty = gateway default)</span>
          </Label>
          <Input
            type="number"
            step="0.1"
            min={-100}
            max={1000}
            value={form.markup_percent ?? ""}
            onChange={(e) =>
              set("markup_percent", e.target.value === "" ? null : Number(e.target.value))
            }
            className="font-mono"
            placeholder="default"
          />
        </div>
        <div>
          <Label className="text-xs">
            Price multiplier
            <span className="ml-1 text-muted-foreground">(1 = the cost)</span>
          </Label>
          <Input
            type="number"
            step="0.1"
            min={0}
            value={form.token_multiplier ?? 1}
            onChange={(e) => set("token_multiplier", Number(e.target.value || 1))}
            className="font-mono"
          />
        </div>
      </div>
      <p className="text-[11px] text-muted-foreground">
        Billed to your users = (tokens × multiplier at these prices, plus audio and searches) × (1 + margin), or what
        the provider charged × multiplier × (1 + margin). A negative margin is a discount.
      </p>
      <div>
        <Label className="text-xs">
          $ per image
          <span className="ml-1 text-muted-foreground">(image models; 0 = priced per token)</span>
        </Label>
        <Input
          type="number"
          step="0.001"
          min={0}
          value={form.cost_per_image ?? 0}
          onChange={(e) => set("cost_per_image", Number(e.target.value || 0))}
          className="font-mono"
        />
      </div>
      <div>
        <Label className="text-xs">
          $ per web search
          <span className="ml-1 text-muted-foreground">(0 = searches not billed)</span>
        </Label>
        <Input
          type="number"
          step="0.001"
          min={0}
          value={form.cost_per_web_search ?? 0}
          onChange={(e) => set("cost_per_web_search", Number(e.target.value || 0))}
          className="font-mono"
        />
      </div>
      <PriceTiersEditor value={form.price_tiers ?? []} onChange={(t) => set("price_tiers", t)} />
      <div className="grid grid-cols-2 gap-3">
        <div>
          <Label className="text-xs">Context window</Label>
          <Input
            type="number"
            value={form.max_context_tokens ?? ""}
            onChange={(e) =>
              set(
                "max_context_tokens",
                e.target.value ? Number(e.target.value) : null,
              )
            }
            className="font-mono"
            placeholder="200000"
          />
        </div>
        <div>
          <Label className="text-xs">Max output tokens</Label>
          <Input
            type="number"
            value={form.max_output_tokens ?? ""}
            onChange={(e) =>
              set(
                "max_output_tokens",
                e.target.value ? Number(e.target.value) : null,
              )
            }
            className="font-mono"
            placeholder="8192 (Claude) · 65536 (o-series)"
          />
        </div>
      </div>
      <div>
        <Label className="text-xs">Description (shown to clients in model pickers)</Label>
        <Textarea
          value={form.description ?? ""}
          onChange={(e) => set("description", e.target.value)}
          placeholder="One or two lines: what this model is best at, its speed/quality tradeoff."
          className="text-xs"
          rows={2}
        />
      </div>
      <div className="rounded-md border border-border p-3 space-y-3">
        <div className="flex items-center gap-2">
          <Switch
            checked={!!form.supports_reasoning}
            onCheckedChange={(v) => {
              set("supports_reasoning", v);
              if (!v) {
                set("reasoning_type", "none" as ReasoningType);
                set("reasoning_levels", []);
              } else if (!form.reasoning_type || form.reasoning_type === "none") {
                set("reasoning_type", "effort" as ReasoningType);
              }
            }}
          />
          <Label className="text-xs">Supports reasoning / thinking</Label>
        </div>
        {form.supports_reasoning && (
          <>
            <div>
              <Label className="text-xs">Reasoning control</Label>
              <Select
                value={form.reasoning_type ?? "effort"}
                onValueChange={(v) => set("reasoning_type", v as ReasoningType)}
              >
                <SelectTrigger>
                  <SelectValue placeholder="How clients request reasoning" />
                </SelectTrigger>
                <SelectContent>
                  <SelectItem value="effort">
                    <span className="font-mono text-[12px]">effort</span>
                    <span className="ml-2 text-muted-foreground text-[11px]">— low/medium/high (OpenAI o-series, Grok)</span>
                  </SelectItem>
                  <SelectItem value="budget">
                    <span className="font-mono text-[12px]">budget</span>
                    <span className="ml-2 text-muted-foreground text-[11px]">— token budget (Claude thinking, Gemini)</span>
                  </SelectItem>
                  <SelectItem value="builtin">
                    <span className="font-mono text-[12px]">builtin</span>
                    <span className="ml-2 text-muted-foreground text-[11px]">— always on, no knob (DeepSeek R1, QwQ)</span>
                  </SelectItem>
                </SelectContent>
              </Select>
            </div>
            {form.reasoning_type === "effort" && (
              <div>
                <Label className="text-xs">Effort levels (comma-separated)</Label>
                <Input
                  value={(form.reasoning_levels ?? []).join(", ")}
                  onChange={(e) =>
                    set(
                      "reasoning_levels",
                      e.target.value
                        .split(",")
                        .map((s) => s.trim())
                        .filter(Boolean),
                    )
                  }
                  className="font-mono"
                  placeholder="minimal, low, medium, high"
                />
              </div>
            )}
          </>
        )}
      </div>
      <div className="flex items-center gap-2">
        <Switch
          checked={!!form.is_custom}
          onCheckedChange={(v) => set("is_custom", v)}
        />
        <Label className="text-xs">Custom (routes via CustomRouter, no LiteLLM)</Label>
      </div>
      <div>
        <Label className="text-xs">Test message (sent only by the Test button)</Label>
        <Input
          value={testMessage}
          onChange={(e) => setTestMessage(e.target.value)}
          placeholder="Reply exactly OK"
          className="text-xs"
        />
      </div>
      {previewResult && (
        <div
          className={`rounded-md border p-3 font-mono text-[11px] ${
            previewResult.ok
              ? "border-border"
              : "border-destructive/40 bg-destructive/5"
          }`}
        >
          {previewResult.ok ? (
            <>
              <div className="mb-1 flex flex-wrap items-center gap-2">
                <Badge variant="secondary" className="font-mono text-[9px]">
                  OK
                </Badge>
                <span className="text-muted-foreground">{previewResult.latency_ms}ms</span>
                {previewResult.credential_label && (
                  <>
                    <span className="text-muted-foreground">·</span>
                    <span>cred={previewResult.credential_label}</span>
                  </>
                )}
              </div>
              <pre className="whitespace-pre-wrap text-foreground">
                {previewResult.response_preview || "(empty)"}
              </pre>
            </>
          ) : (
            <>
              <div className="mb-1 flex flex-wrap items-center gap-2">
                <Badge variant="destructive" className="font-mono text-[9px]">
                  FAIL
                </Badge>
                {previewResult.upstream_status !== undefined && previewResult.upstream_status > 0 && (
                  <Badge variant="outline" className="font-mono text-[9px]">
                    HTTP {previewResult.upstream_status}
                  </Badge>
                )}
                {previewResult.error_class && (
                  <Badge variant="outline" className="font-mono text-[9px]">
                    {previewResult.error_class}
                  </Badge>
                )}
              </div>
              {previewResult.error_hint && (
                <p className="mb-1 text-muted-foreground">{previewResult.error_hint}</p>
              )}
              <pre className="whitespace-pre-wrap break-all">{previewResult.error}</pre>
              {(previewResult.raw_request != null || previewResult.raw_response != null) && (
                <details className="mt-2">
                  <summary className="cursor-pointer text-muted-foreground">raw request/response</summary>
                  {previewResult.raw_request != null && (
                    <>
                      <div className="mt-1 text-muted-foreground">sent:</div>
                      <pre className="whitespace-pre-wrap break-all">
                        {JSON.stringify(previewResult.raw_request, null, 2)}
                      </pre>
                    </>
                  )}
                  {previewResult.raw_response != null && (
                    <>
                      <div className="mt-1 text-muted-foreground">received:</div>
                      <pre className="whitespace-pre-wrap break-all">
                        {JSON.stringify(previewResult.raw_response, null, 2)}
                      </pre>
                    </>
                  )}
                </details>
              )}
            </>
          )}
        </div>
      )}
      <DialogFooter className="flex flex-row gap-2">
        <Button
          variant="outline"
          disabled={
            preview.isPending ||
            !form.provider_slug ||
            !form.real_model_id
          }
          onClick={async () => {
            try {
              setPreviewResult(null);
              const r = await preview.mutateAsync({
                provider_slug: form.provider_slug,
                real_model_id: form.real_model_id,
                is_custom: !!form.is_custom,
                message: testMessage.trim() || "Reply exactly OK",
              });
              setPreviewResult(r);
            } catch (exc) {
              setPreviewResult({
                ok: false,
                latency_ms: 0,
                error: (exc as Error).message,
              });
            }
          }}
        >
          {preview.isPending ? "Testing..." : "Test"}
        </Button>
        <Button
          disabled={
            busy ||
            !form.alias ||
            !form.provider_slug ||
            !form.real_model_id
          }
          onClick={async () => {
            try {
              setBusy(true);
              await onSubmit(form);
            } finally {
              setBusy(false);
            }
          }}
        >
          {busy ? "Saving..." : submitLabel}
        </Button>
      </DialogFooter>
    </div>
  );
}

export default function Models() {
  const models = useModels();
  const providers = useProviders();
  const create = useCreateModel();
  const archive = useArchiveModel();
  const unarchive = useUnarchiveModel();
  const hardDelete = useHardDeleteModel();
  const [openNew, setOpenNew] = useState(false);
  const [editing, setEditing] = useState<ModelRow | null>(null);
  const [search, setSearch] = useState("");
  const [searchParams, setSearchParams] = useSearchParams();
  const queryProvider = searchParams.get("provider") ?? "";
  const queryReal = searchParams.get("real") ?? "";

  // Auto-open the dialog and prefill provider/real_model_id when
  // navigated here from Providers' UpstreamModelsPanel "+" button.
  useEffect(() => {
    if (queryProvider || queryReal) {
      setOpenNew(true);
    }
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [queryProvider, queryReal]);

  const clearPrefill = () => {
    if (searchParams.has("provider") || searchParams.has("real")) {
      searchParams.delete("provider");
      searchParams.delete("real");
      setSearchParams(searchParams);
    }
  };

  const initialModel = useMemo<ModelInput>(
    () => ({ ...blank, provider_slug: queryProvider, real_model_id: queryReal }),
    [queryProvider, queryReal],
  );

  const providerStatus = new Map(
    (providers.data?.rows ?? []).map((p) => [p.slug, p.configured]),
  );

  const allModels = models.data?.rows ?? [];
  const filteredModels = (() => {
    const needle = search.trim().toLowerCase();
    if (!needle) return allModels;
    return allModels.filter(
      (m) =>
        m.alias.toLowerCase().includes(needle) ||
        m.provider_slug.toLowerCase().includes(needle) ||
        m.real_model_id.toLowerCase().includes(needle),
    );
  })();

  // Group-by-provider mode. Cosmetic only; the underlying rows are
  // unchanged so search, export, and edit handlers stay identical.
  const [groupByProvider, setGroupByProvider] = useState(false);
  const [viewMode, setViewMode] = useState<"table" | "by-category">("table");
  // Track which providers the user has OPENED. Default empty = every
  // group collapsed; the operator clicks a header to reveal its rows.
  const [expandedProviders, setExpandedProviders] = useState<Set<string>>(
    new Set(),
  );
  const toggleProvider = (slug: string) =>
    setExpandedProviders((s) => {
      const next = new Set(s);
      if (next.has(slug)) next.delete(slug);
      else next.add(slug);
      return next;
    });
  const groupedModels = (() => {
    const map = new Map<string, ModelRow[]>();
    for (const m of filteredModels) {
      const key = m.provider_slug || "—";
      const arr = map.get(key) ?? [];
      arr.push(m);
      map.set(key, arr);
    }
    return Array.from(map.entries())
      .map(([slug, rows]) => ({ slug, rows }))
      // Configured providers (active credential present) bubble to the
      // top so the operator's eye lands on what actually works. Within
      // each tier we sort alphabetically for stable ordering.
      .sort((a, b) => {
        const aOk = providerStatus.get(a.slug) === true ? 0 : 1;
        const bOk = providerStatus.get(b.slug) === true ? 0 : 1;
        if (aOk !== bOk) return aOk - bOk;
        return a.slug.localeCompare(b.slug);
      });
  })();

  return (
    <PageContainer>
      <SectionHeader
        title="Models"
        description="Aliases and their prices."
        action={
          <div className="flex items-center gap-2">
            <PriceCheckButton />
            <Dialog
              open={openNew}
              onOpenChange={(o) => {
                setOpenNew(o);
                if (!o) clearPrefill();
              }}
            >
              <DialogTrigger asChild>
                <Button size="sm">
                  <Plus className="mr-1 h-4 w-4" /> New model
                </Button>
              </DialogTrigger>
              <DialogContent>
                <DialogHeader>
                  <DialogTitle>New model alias</DialogTitle>
                  <DialogDescription>
                    Expose an upstream model under a stable alias on /v1/models.
                  </DialogDescription>
                </DialogHeader>
                <ModelForm
                  initial={initialModel}
                  submitLabel="Create"
                  onSubmit={async (f) => {
                    try {
                      await create.mutateAsync(f);
                      toast.success(`Model "${f.alias}" created`);
                      setOpenNew(false);
                      clearPrefill();
                    } catch (exc) {
                      toast.error(`Create failed: ${(exc as Error).message}`);
                    }
                  }}
                />
              </DialogContent>
            </Dialog>
          </div>
        }
      />

      <PriceAlertsBanner />

      <Alert>
        <FileText className="h-4 w-4" />
        <AlertTitle>Live catalogue</AlertTitle>
        <AlertDescription>
          Edits take effect immediately on the gateway's in-memory cache - no
          restart, no YAML editing. The DB is the source of truth.
        </AlertDescription>
      </Alert>

      {models.error ? (
        <div className="surface rounded-lg p-6 text-sm text-destructive">
          Failed to load: {String((models.error as Error).message)}
        </div>
      ) : models.isLoading ? (
        <div className="surface rounded-lg p-6 text-sm text-muted-foreground">
          Loading...
        </div>
      ) : viewMode === "by-category" ? (
        <>
          <div className="mt-4 flex items-center gap-2">
            <div className="surface flex flex-1 items-center gap-2 rounded-lg px-3 py-2 text-xs text-muted-foreground">
              Grouped by credential category. Same alias can appear in multiple tiers.
            </div>
            <Button
              size="sm"
              variant="secondary"
              onClick={() => setViewMode("table")}
              className="shrink-0"
            >
              <List className="mr-1 h-3.5 w-3.5" />
              Table view
            </Button>
          </div>
          <ModelsByCategoryView />
        </>
      ) : (
        <>
        <div className="mt-4 flex items-center gap-2">
          <div className="surface flex flex-1 items-center gap-2 rounded-lg px-3 py-2">
            <Search className="h-3.5 w-3.5 text-muted-foreground" />
            <input
              type="search"
              value={search}
              onChange={(e) => setSearch(e.target.value)}
              placeholder="Search models (alias, provider, real model id)…"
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
            {search ? `${filteredModels.length}/${allModels.length}` : `${allModels.length}`}
          </span>
          <Button
            size="sm"
            variant={groupByProvider ? "secondary" : "outline"}
            onClick={() => setGroupByProvider((v) => !v)}
            className="shrink-0"
            title="Group rows by provider"
          >
            <Group className="mr-1 h-3.5 w-3.5" />
            By provider
          </Button>
          <Button
            size="sm"
            variant="outline"
            onClick={() => setViewMode("by-category")}
            className="shrink-0"
            title="Show models grouped by credential category (free / pro / enterprise)"
          >
            <Layers className="mr-1 h-3.5 w-3.5" />
            By category
          </Button>
          <ExportButton
            rows={filteredModels}
            filename="models"
            columns={[
              { key: "alias", label: "alias" },
              { key: "provider_slug", label: "provider" },
              { key: "real_model_id", label: "real_model_id" },
              { key: "cost_per_1k_input_tokens", label: "input_per_1k" },
              { key: "cost_per_1k_output_tokens", label: "output_per_1k" },
              { key: "cost_per_1k_cache_read_tokens", label: "cache_read_per_1k" },
              { key: "cost_per_1k_cache_write_tokens", label: "cache_write_per_1k" },
              { key: "cost_per_minute_audio", label: "audio_per_minute" },
              { key: "token_multiplier", label: "token_multiplier" },
              { key: "pricing_source", label: "pricing_source" },
              { key: "markup_percent", label: "markup_percent" },
              { key: "max_context_tokens", label: "max_context" },
              { key: "is_custom", label: "custom" },
            ]}
          />
        </div>
        <TableScroll className="mt-4">
          <div className="min-w-[1280px]">
          <div className="grid grid-cols-[2.4fr_0.9fr_1.6fr_0.7fr_0.7fr_0.7fr_0.7fr_0.8fr_0.5fr_0.7fr_auto] items-center gap-3 border-b border-border bg-secondary/40 px-4 py-2.5 font-mono text-[10px] uppercase tracking-wider text-muted-foreground">
            <div>Alias</div>
            <div>Provider</div>
            <div>Real model id</div>
            <div className="text-right">Input</div>
            <div className="text-right">Output</div>
            <div
              className="text-right"
              title="Cache read - tokens served from the provider's prompt cache (cheap)"
            >
              Cache R
            </div>
            <div
              className="text-right"
              title="Cache write - tokens billed to populate the provider's cache (one-time)"
            >
              Cache W
            </div>
            <div
              className="text-right"
              title="Per-minute price for audio/speech-to-text (whisper-1, whisper-large-v3, ...)"
            >
              Audio/min
            </div>
            <div
              className="text-right"
              title="Price multiplier and margin: billed = cost × multiplier × (1 + margin)."
            >
              Price
            </div>
            <div className="text-right">Context</div>
            <div className="w-16 text-right">Actions</div>
          </div>
          {(() => {
            const renderRow = (m: ModelRow) => {
              const ok = providerStatus.get(m.provider_slug);
              return (
                <div
                  key={m.alias}
                  className={`grid grid-cols-[2.4fr_0.9fr_1.6fr_0.7fr_0.7fr_0.7fr_0.7fr_0.8fr_0.5fr_0.7fr_auto] items-center gap-3 px-4 py-3 hover:bg-secondary/30${m.archived_at ? " opacity-55" : ""}`}
                >
                  <div className="flex items-center gap-2 min-w-0" title={m.alias}>
                    <span className="truncate text-sm font-medium font-mono">
                      {m.alias}
                    </span>
                    {m.is_custom && (
                      <Badge variant="outline" className="text-[10px]">
                        custom
                      </Badge>
                    )}
                    {m.archived_at && (
                      <Badge
                        variant="outline"
                        className="text-[10px] text-muted-foreground border-muted-foreground/40"
                        title={`Archived ${new Date(m.archived_at).toLocaleString()} — hidden from users, billing history kept`}
                      >
                        archived
                      </Badge>
                    )}
                  </div>
                  <div className="flex items-center gap-1 font-mono text-xs">
                    <span>{m.provider_slug}</span>
                    {ok === false && (
                      <Badge
                        variant="outline"
                        className="text-[10px] text-destructive border-destructive/40"
                      >
                        no key
                      </Badge>
                    )}
                    <Badge
                      variant="outline"
                      className={`text-[10px] font-mono border ${KIND_BADGE_CLASS[m.kind ?? "chat"]}`}
                      title={`Modality: ${m.kind ?? "chat"}`}
                    >
                      {m.kind ?? "chat"}
                    </Badge>
                    {m.supports_reasoning && (
                      <Badge
                        variant="outline"
                        className="text-[10px] font-mono border border-primary/40 text-primary"
                        title={
                          m.reasoning_type === "effort" && m.reasoning_levels?.length
                            ? `Reasoning: effort (${m.reasoning_levels.join(", ")})`
                            : `Reasoning: ${m.reasoning_type || "builtin"}`
                        }
                      >
                        {m.reasoning_type && m.reasoning_type !== "none"
                          ? m.reasoning_type
                          : "reasoning"}
                      </Badge>
                    )}
                  </div>
                  <div
                    className="truncate font-mono text-xs text-muted-foreground"
                    title={m.real_model_id}
                  >
                    {m.real_model_id}
                  </div>
                  <div className="text-right font-mono text-xs">
                    {fmtCost(m.cost_per_1k_input_tokens)}
                  </div>
                  <div className="text-right font-mono text-xs">
                    {fmtCost(m.cost_per_1k_output_tokens)}
                  </div>
                  <div className="text-right font-mono text-xs">
                    {fmtCost(m.cost_per_1k_cache_read_tokens)}
                  </div>
                  <div className="text-right font-mono text-xs">
                    {fmtCost(m.cost_per_1k_cache_write_tokens)}
                  </div>
                  <div className="text-right font-mono text-xs">
                    {fmtAudioCost(m.cost_per_minute_audio)}
                  </div>
                  <div
                    className={`text-right font-mono text-xs ${
                      (m.token_multiplier && m.token_multiplier !== 1) || m.markup_percent != null
                        ? "text-warning"
                        : "text-muted-foreground"
                    }`}
                    title={`Cost: ${m.pricing_source === "price_list" ? "always these prices" : "what the provider charged, else these prices"}; margin: ${m.markup_percent == null ? "gateway default" : `${m.markup_percent}%`}`}
                  >
                    {fmtMult(m.token_multiplier ?? 1)}
                    {m.markup_percent != null && <div>{m.markup_percent > 0 ? "+" : ""}{m.markup_percent}%</div>}
                    {m.pricing_source === "price_list" && <div>own prices</div>}
                  </div>
                  <div className="text-right font-mono text-xs text-muted-foreground">
                    {fmtCtx(m.max_context_tokens)}
                  </div>
                  <div className="flex items-center justify-end gap-1">
                    <Button
                      size="icon"
                      variant="ghost"
                      className="h-7 w-7"
                      aria-label={`Edit model ${m.alias}`}
                      title={`Edit model ${m.alias}`}
                      onClick={() => setEditing(m)}
                    >
                      <Pencil className="h-3.5 w-3.5" />
                    </Button>
                    {m.archived_at ? (
                      <Button
                        size="icon"
                        variant="ghost"
                        className="h-7 w-7"
                        aria-label={`Restore model ${m.alias}`}
                        title={`Restore model ${m.alias} (make it available to users again)`}
                        onClick={async () => {
                          try {
                            await unarchive.mutateAsync(m.alias);
                            toast.success("Model restored");
                          } catch (exc) {
                            toast.error(
                              `Restore failed: ${(exc as Error).message}`,
                            );
                          }
                        }}
                      >
                        <ArchiveRestore className="h-3.5 w-3.5" />
                      </Button>
                    ) : (
                      <Button
                        size="icon"
                        variant="ghost"
                        className="h-7 w-7"
                        aria-label={`Archive model ${m.alias}`}
                        title={`Archive model ${m.alias} (hide from users, keep billing history)`}
                        onClick={async () => {
                          if (
                            !confirm(
                              `Archive "${m.alias}"? It is hidden from users but its consumption history is kept. You can restore it anytime.`,
                            )
                          )
                            return;
                          try {
                            await archive.mutateAsync(m.alias);
                            toast.success("Model archived");
                          } catch (exc) {
                            toast.error(
                              `Archive failed: ${(exc as Error).message}`,
                            );
                          }
                        }}
                      >
                        <Archive className="h-3.5 w-3.5" />
                      </Button>
                    )}
                    <Button
                      size="icon"
                      variant="ghost"
                      className="h-7 w-7 text-destructive hover:text-destructive"
                      aria-label={`Delete model ${m.alias}`}
                      title={`Permanently delete ${m.alias} (only if it has no consumption)`}
                      onClick={async () => {
                        if (
                          !confirm(
                            `Permanently delete "${m.alias}"?\n\nThis cannot be undone. It is refused if the model has any consumption history — archive it instead.`,
                          )
                        )
                          return;
                        try {
                          await hardDelete.mutateAsync(m.alias);
                          toast.success("Model deleted");
                        } catch (exc) {
                          const msg = (exc as Error).message;
                          toast.error(
                            /in.?use|consumption/i.test(msg)
                              ? "Can't delete: this model has consumption history. Archive it instead."
                              : `Delete failed: ${msg}`,
                          );
                        }
                      }}
                    >
                      <Trash2 className="h-3.5 w-3.5" />
                    </Button>
                  </div>
                </div>
              );
            };
            if (filteredModels.length === 0) {
              return (
                <div className="p-8 text-center text-sm text-muted-foreground">
                  {allModels.length === 0
                    ? "Catalogue is empty. Click \"New model\" to add one."
                    : `No models match “${search}”.`}
                </div>
              );
            }
            if (!groupByProvider) {
              return (
                <div className="divide-y divide-border">
                  {filteredModels.map(renderRow)}
                </div>
              );
            }
            return (
              <div>
                {groupedModels.map((g) => {
                  const collapsed = !expandedProviders.has(g.slug);
                  const ok = providerStatus.get(g.slug);
                  return (
                    <div key={g.slug} className="border-b border-border last:border-b-0">
                      <button
                        type="button"
                        onClick={() => toggleProvider(g.slug)}
                        aria-expanded={!collapsed}
                        aria-label={`Toggle ${g.slug} models`}
                        className="flex w-full items-center gap-2 bg-secondary/30 px-4 py-2 text-left hover:bg-secondary/50"
                      >
                        {collapsed ? (
                          <ChevronRight className="h-3.5 w-3.5 text-muted-foreground" />
                        ) : (
                          <ChevronDown className="h-3.5 w-3.5 text-muted-foreground" />
                        )}
                        <span className="font-mono text-[12px] font-medium">
                          {g.slug}
                        </span>
                        <span className="font-mono text-[10px] text-muted-foreground">
                          {g.rows.length} model{g.rows.length !== 1 ? "s" : ""}
                        </span>
                        {ok === false && (
                          <Badge
                            variant="outline"
                            className="text-[10px] text-destructive border-destructive/40"
                          >
                            no active credential
                          </Badge>
                        )}
                        {ok === true && (
                          <Badge
                            variant="outline"
                            className="text-[10px] text-emerald-500 border-emerald-500/40"
                          >
                            configured
                          </Badge>
                        )}
                      </button>
                      {!collapsed && (
                        <div className="divide-y divide-border">
                          {g.rows.map(renderRow)}
                        </div>
                      )}
                    </div>
                  );
                })}
              </div>
            );
          })()}
          </div>
        </TableScroll>
        </>
      )}

      <Dialog open={!!editing} onOpenChange={(o) => !o && setEditing(null)}>
        <DialogContent>
          <DialogHeader>
            <DialogTitle>Edit {editing?.alias}</DialogTitle>
            <DialogDescription>
              Provider / upstream model / modality / pricing for this alias.
            </DialogDescription>
          </DialogHeader>
          {editing && (
            <EditModelForm row={editing} onClose={() => setEditing(null)} />
          )}
        </DialogContent>
      </Dialog>
    </PageContainer>
  );
}

function EditModelForm({
  row,
  onClose,
}: {
  row: ModelRow;
  onClose: () => void;
}) {
  const update = useUpdateModel(row.alias);
  return (
    <ModelForm
      isEdit
      initial={{
        alias: row.alias,
        provider_slug: row.provider_slug,
        real_model_id: row.real_model_id,
        kind: row.kind ?? "chat",
        cost_per_1k_input_tokens: row.cost_per_1k_input_tokens,
        cost_per_1k_output_tokens: row.cost_per_1k_output_tokens,
        cost_per_1k_cache_read_tokens: row.cost_per_1k_cache_read_tokens,
        cost_per_1k_cache_write_tokens: row.cost_per_1k_cache_write_tokens,
        cost_per_minute_audio: row.cost_per_minute_audio,
        token_multiplier: row.token_multiplier ?? 1,
        pricing_source: row.pricing_source ?? "auto",
        markup_percent: row.markup_percent ?? null,
        price_tiers: row.price_tiers ?? [],
        cost_per_web_search: row.cost_per_web_search ?? 0,
        cost_per_image: row.cost_per_image ?? 0,
        max_context_tokens: row.max_context_tokens,
        max_output_tokens: row.max_output_tokens,
        is_custom: row.is_custom,
        description: row.description ?? "",
        supports_reasoning: row.supports_reasoning ?? false,
        reasoning_type: row.reasoning_type ?? "none",
        reasoning_levels: row.reasoning_levels ?? [],
      }}
      submitLabel="Save"
      onSubmit={async (f) => {
        try {
          await update.mutateAsync({
            provider_slug: f.provider_slug,
            real_model_id: f.real_model_id,
            kind: f.kind,
            cost_per_1k_input_tokens: f.cost_per_1k_input_tokens,
            cost_per_1k_output_tokens: f.cost_per_1k_output_tokens,
            cost_per_1k_cache_read_tokens: f.cost_per_1k_cache_read_tokens,
            cost_per_1k_cache_write_tokens: f.cost_per_1k_cache_write_tokens,
            cost_per_minute_audio: f.cost_per_minute_audio,
            token_multiplier: f.token_multiplier,
            pricing_source: f.pricing_source,
            markup_percent: f.markup_percent,
            price_tiers: f.price_tiers,
            cost_per_web_search: f.cost_per_web_search,
            cost_per_image: f.cost_per_image,
            max_context_tokens: f.max_context_tokens,
            max_output_tokens: f.max_output_tokens,
            is_custom: f.is_custom,
            description: f.description,
            supports_reasoning: f.supports_reasoning,
            reasoning_type: f.reasoning_type,
            reasoning_levels: f.reasoning_levels,
          });
          toast.success("Model updated");
          onClose();
        } catch (exc) {
          toast.error(`Update failed: ${(exc as Error).message}`);
        }
      }}
    />
  );
}
