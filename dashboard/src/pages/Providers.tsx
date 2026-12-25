import { useMemo, useState } from "react";
import { Link, useNavigate } from "react-router-dom";
import {
  AlertCircle, AlertTriangle, ArrowRight, CheckCircle2, ChevronDown,
  ChevronRight, Copy, KeyRound, Loader2, Pencil, Plus, Search, Trash2, X,
} from "lucide-react";
import { PageContainer, SectionHeader } from "@/components/admin/Primitives";
import { Alert, AlertDescription, AlertTitle } from "@/components/ui/alert";
import {
  Dialog, DialogContent, DialogDescription, DialogFooter, DialogHeader, DialogTitle, DialogTrigger,
} from "@/components/ui/dialog";
import { Button } from "@/components/ui/button";
import { Input } from "@/components/ui/input";
import { Label } from "@/components/ui/label";
import { Badge } from "@/components/ui/badge";
import { Checkbox } from "@/components/ui/checkbox";
import { TableScroll } from "@/components/ui/table-scroll";
import {
  Select, SelectContent, SelectItem, SelectTrigger, SelectValue,
} from "@/components/ui/select";
import { toast } from "sonner";
import {
  ProviderInput,
  ProviderRow,
  useCreateProvider,
  useDeleteProvider,
  useProviders,
  useUpdateProvider,
  useUpstreamModels,
} from "@/lib/api/config";
import { UpstreamModelsPanel } from "@/components/admin/UpstreamModelsPanel";
import { withBase } from "@/lib/base";

const blank: ProviderInput = {
  slug: "",
  name: "",
  base_url: "",
  compat: "openai",
  env_var: "",
  auth_type: "api_key",
};

type AuthTypeMeta = {
  value: string;
  label: string;
  help: string;
  // Preview of the fields that will appear on the Credentials page.
  preview: { name: string; label: string; secret: boolean; required: boolean }[];
};

const AUTH_TYPES: AuthTypeMeta[] = [
  {
    value: "api_key",
    label: "API key (single token)",
    help: "OpenAI / Anthropic / DeepSeek style",
    preview: [{ name: "value", label: "API key", secret: true, required: true }],
  },
  {
    value: "api_key_header",
    label: "API key in custom header",
    help: "Pick the header name + value",
    preview: [
      { name: "header_name", label: "Header name", secret: false, required: true },
      { name: "value", label: "API key", secret: true, required: true },
    ],
  },
  {
    value: "basic_auth",
    label: "Basic auth (user + password)",
    help: "RFC 7617",
    preview: [
      { name: "username", label: "Username", secret: false, required: true },
      { name: "password", label: "Password", secret: true, required: true },
    ],
  },
  {
    value: "multi_field",
    label: "Multi-field (e.g. AWS access + secret)",
    help: "Generic multi-secret",
    preview: [
      { name: "access_key_id", label: "Access Key ID", secret: false, required: true },
      { name: "secret_access_key", label: "Secret Access Key", secret: true, required: true },
      { name: "region", label: "Region", secret: false, required: false },
    ],
  },
  {
    value: "oauth2",
    label: "OAuth2 (paste tokens)",
    help: "Manual paste, refresh loop runs",
    preview: [
      { name: "access_token", label: "Access token", secret: true, required: true },
      { name: "refresh_token", label: "Refresh token", secret: true, required: false },
      { name: "expires_at", label: "Expires at (unix seconds)", secret: false, required: false },
      { name: "token_endpoint", label: "Token endpoint URL", secret: false, required: false },
      { name: "client_id", label: "Client ID", secret: false, required: false },
    ],
  },
  {
    value: "claude_code",
    label: "Claude Code OAuth",
    help: "Anthropic via Claude Code OAuth flow",
    preview: [
      { name: "access_token", label: "Access token", secret: true, required: true },
      { name: "refresh_token", label: "Refresh token", secret: true, required: false },
      { name: "expires_at", label: "Expires at (unix milliseconds)", secret: false, required: false },
    ],
  },
  {
    value: "github_copilot",
    label: "GitHub Copilot",
    help: "GitHub OAuth → short-lived API key",
    preview: [
      { name: "oauth_token", label: "GitHub OAuth token (gho_...)", secret: true, required: true },
      { name: "api_key", label: "Copilot API key (cached)", secret: true, required: false },
      { name: "api_key_expires_at", label: "API key expires at", secret: false, required: false },
    ],
  },
  {
    value: "aws_bedrock",
    label: "AWS Bedrock (SigV4)",
    help: "Anthropic / Llama / Mistral on Bedrock",
    preview: [
      { name: "aws_access_key_id", label: "AWS Access Key ID", secret: false, required: true },
      { name: "aws_secret_access_key", label: "AWS Secret Access Key", secret: true, required: true },
      { name: "aws_region_name", label: "AWS Region", secret: false, required: true },
      { name: "aws_session_token", label: "AWS Session Token (STS)", secret: true, required: false },
    ],
  },
  {
    value: "vertex_ai",
    label: "Google Vertex AI (service account)",
    help: "Paste the GCP service-account JSON",
    preview: [
      { name: "project_id", label: "GCP project id", secret: false, required: true },
      { name: "location", label: "Region (e.g. us-east5)", secret: false, required: true },
      { name: "service_account_json", label: "Service-account JSON", secret: true, required: true },
    ],
  },
  {
    value: "azure_openai",
    label: "Azure OpenAI (multi-field)",
    help: "api_key + endpoint + api_version + deployment",
    preview: [
      { name: "api_key", label: "Azure API key", secret: true, required: true },
      { name: "endpoint", label: "Endpoint URL (https://*.openai.azure.com)", secret: false, required: true },
      { name: "api_version", label: "API version (e.g. 2024-08-01-preview)", secret: false, required: true },
      { name: "deployment_name", label: "Default deployment", secret: false, required: false },
    ],
  },
  {
    value: "custom",
    label: "Custom (CustomRouter)",
    help: "Free-form, requires CustomRouter handler",
    preview: [],
  },
];

function ProviderForm({
  initial,
  onSubmit,
  submitLabel,
  isEdit = false,
}: {
  initial: ProviderInput;
  onSubmit: (p: ProviderInput) => Promise<void> | void;
  submitLabel: string;
  isEdit?: boolean;
}) {
  const [form, setForm] = useState<ProviderInput>(initial);
  const [busy, setBusy] = useState(false);
  const set = <K extends keyof ProviderInput>(k: K, v: ProviderInput[K]) =>
    setForm((f) => ({ ...f, [k]: v }));

  return (
    <div className="grid gap-4">
      <div className="grid grid-cols-2 gap-3">
        <div>
          <Label className="text-xs">Display name</Label>
          <Input
            value={form.name}
            onChange={(e) => set("name", e.target.value)}
            placeholder="OpenAI"
          />
        </div>
        <div>
          <Label className="text-xs">Slug</Label>
          <Input
            value={form.slug}
            disabled={isEdit}
            onChange={(e) => set("slug", e.target.value.toLowerCase())}
            placeholder="openai"
            className="font-mono"
          />
        </div>
      </div>
      <div>
        <Label className="text-xs">Auth type (drives the credential form)</Label>
        <Select
          value={form.auth_type ?? "api_key"}
          onValueChange={(v) => set("auth_type", v)}
        >
          <SelectTrigger>
            <SelectValue />
          </SelectTrigger>
          <SelectContent>
            {AUTH_TYPES.map((t) => (
              <SelectItem key={t.value} value={t.value}>
                <div className="flex flex-col">
                  <span>{t.label}</span>
                  <span className="text-[10px] opacity-60">{t.help}</span>
                </div>
              </SelectItem>
            ))}
          </SelectContent>
        </Select>
        {(() => {
          const meta = AUTH_TYPES.find((t) => t.value === (form.auth_type ?? "api_key"));
          if (!meta || meta.preview.length === 0) return null;
          return (
            <div className="mt-2 rounded-md border border-border bg-secondary/30 px-3 py-2">
              <div className="text-[10px] uppercase tracking-wider text-muted-foreground mb-1.5">
                Credential fields you'll fill in next
              </div>
              <ul className="grid grid-cols-2 gap-x-3 gap-y-0.5 text-xs">
                {meta.preview.map((f) => (
                  <li key={f.name} className="flex items-center gap-1.5">
                    {f.secret ? (
                      <span className="font-mono text-[10px] opacity-60">[secret]</span>
                    ) : (
                      <span className="font-mono text-[10px] opacity-60">[text]</span>
                    )}
                    <span>{f.label}</span>
                    {!f.required && <span className="opacity-50">(optional)</span>}
                  </li>
                ))}
              </ul>
            </div>
          );
        })()}
      </div>
      <div>
        <Label className="text-xs">Base URL (optional, openai-compat only)</Label>
        <Input
          value={form.base_url ?? ""}
          onChange={(e) => set("base_url", e.target.value || null)}
          placeholder="https://api.example.com/v1"
          className="font-mono"
        />
      </div>
      <div className="grid grid-cols-2 gap-3">
        <div>
          <Label className="text-xs">Compat dialect (LiteLLM routing)</Label>
          <Select
            value={form.compat ?? "openai"}
            onValueChange={(v) => set("compat", v)}
          >
            <SelectTrigger>
              <SelectValue />
            </SelectTrigger>
            <SelectContent>
              <SelectItem value="openai">openai</SelectItem>
              <SelectItem value="anthropic">anthropic</SelectItem>
              <SelectItem value="openai_compat">openai_compat</SelectItem>
              <SelectItem value="bedrock">bedrock</SelectItem>
              <SelectItem value="vertex_ai">vertex_ai</SelectItem>
              <SelectItem value="azure">azure</SelectItem>
              <SelectItem value="soniox">soniox</SelectItem>
              <SelectItem value="custom">custom</SelectItem>
            </SelectContent>
          </Select>
        </div>
        <div>
          <Label className="text-xs">Env var (legacy fallback, api_key only)</Label>
          <Input
            value={form.env_var ?? ""}
            onChange={(e) => set("env_var", e.target.value || null)}
            placeholder="OPENAI_API_KEY"
            className="font-mono"
          />
        </div>
      </div>
      <div className="grid gap-2 rounded-md border border-border/40 p-3">
        <div className="text-xs font-medium">Billing</div>
        {([
          ["inline_cost", "The provider returns each call's cost in its answer", "The gateway bills what the provider charged (OpenRouter, Vercel AI Gateway, xAI…) instead of the model's prices."],
          ["keep_cache_control", "Forward prompt cache markers", "Sends the client's cache_control markers as they are, for routers that cache Anthropic prompts."],
        ] as const).map(([key, label, help]) => (
          <label key={key} className="flex items-start gap-2 text-xs">
            <Checkbox
              checked={form.metadata?.[key] === true}
              onCheckedChange={(c) =>
                set("metadata", { ...(form.metadata ?? {}), [key]: c === true })
              }
              className="mt-0.5"
            />
            <span>
              <span className="font-medium">{label}</span>
              <span className="block text-muted-foreground">{help}</span>
            </span>
          </label>
        ))}
        <p className="text-[11px] text-muted-foreground">
          Both are on automatically for ai-gateway.vercel.sh; cache markers also for openrouter.ai.
        </p>
      </div>
      <DialogFooter>
        <Button
          onClick={async () => {
            try {
              setBusy(true);
              await onSubmit(form);
            } finally {
              setBusy(false);
            }
          }}
          disabled={busy || !form.slug || !form.name}
        >
          {busy ? "Saving..." : submitLabel}
        </Button>
      </DialogFooter>
    </div>
  );
}

export default function Providers() {
  const navigate = useNavigate();
  const { data, isLoading, error } = useProviders();
  const createMut = useCreateProvider();
  const deleteMut = useDeleteProvider();
  const [openNew, setOpenNew] = useState(false);
  const [editing, setEditing] = useState<ProviderRow | null>(null);
  const [search, setSearch] = useState("");
  const [expanded, setExpanded] = useState<Set<string>>(new Set());

  const allRows = data?.rows ?? [];
  const filteredRows = useMemo(() => {
    const needle = search.trim().toLowerCase();
    if (!needle) return allRows;
    return allRows.filter(
      (p) =>
        p.slug.toLowerCase().includes(needle) ||
        p.name.toLowerCase().includes(needle) ||
        (p.base_url ?? "").toLowerCase().includes(needle) ||
        (p.env_var ?? "").toLowerCase().includes(needle) ||
        p.compat.toLowerCase().includes(needle) ||
        p.auth_type.toLowerCase().includes(needle),
    );
  }, [allRows, search]);

  const toggleExpand = (slug: string) => {
    setExpanded((prev) => {
      const next = new Set(prev);
      if (next.has(slug)) next.delete(slug);
      else next.add(slug);
      return next;
    });
  };

  return (
    <PageContainer>
      <SectionHeader
        title="Providers"
        description="Where calls can go. Changes apply live."
        action={
          <Dialog open={openNew} onOpenChange={setOpenNew}>
            <DialogTrigger asChild>
              <Button size="sm">
                <Plus className="mr-1 h-4 w-4" /> New provider
              </Button>
            </DialogTrigger>
            <DialogContent>
              <DialogHeader>
                <DialogTitle>New provider</DialogTitle>
                <DialogDescription>
                  Register an upstream API the gateway can route credentials
                  through.
                </DialogDescription>
              </DialogHeader>
              <ProviderForm
                initial={blank}
                submitLabel="Create"
                onSubmit={async (f) => {
                  try {
                    await createMut.mutateAsync({
                      ...f,
                      base_url: f.base_url || null,
                      env_var: f.env_var || null,
                    });
                    const isOAuthFlow = f.auth_type && f.auth_type !== "api_key";
                    toast.success(
                      isOAuthFlow
                        ? `Provider "${f.slug}" created → go to Credentials to paste tokens`
                        : `Provider "${f.slug}" created → go to Credentials to add an API key`,
                      {
                        action: {
                          label: "Open Credentials",
                          onClick: () => {
                            window.location.href = withBase("credentials");
                          },
                        },
                        duration: 8000,
                      },
                    );
                    setOpenNew(false);
                  } catch (exc) {
                    toast.error(`Create failed: ${(exc as Error).message}`);
                  }
                }}
              />
            </DialogContent>
          </Dialog>
        }
      />

      {error ? (
        <div className="surface rounded-lg p-6 text-sm text-destructive">
          Failed to load providers: {String((error as Error).message)}
        </div>
      ) : isLoading ? (
        <div className="surface rounded-lg p-6 text-sm text-muted-foreground">
          Loading providers...
        </div>
      ) : (
        <>
        <Alert>
          <KeyRound className="h-4 w-4" />
          <AlertTitle>Two-step setup</AlertTitle>
          <AlertDescription>
            (1) Define a provider here (auth_type, compat, base URL). (2) Add the
            actual key/token on the{" "}
            <Link to="/credentials" className="underline">Credentials</Link>{" "}
            page. The credential form there adapts its fields to the provider's
            auth_type (Claude Code → 3 OAuth fields, basic_auth → user+password,
            etc.).
          </AlertDescription>
        </Alert>
        {/* Search bar */}
        <div className="mt-4 flex items-center gap-2">
          <div className="surface flex flex-1 items-center gap-2 rounded-lg px-3 py-2">
            <Search className="h-3.5 w-3.5 text-muted-foreground" />
            <input
              type="search"
              value={search}
              onChange={(e) => setSearch(e.target.value)}
              placeholder="Search providers (slug, name, base URL, env var, compat, auth type)…"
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
            {search
              ? `${filteredRows.length}/${allRows.length}`
              : `${allRows.length}`}
          </span>
        </div>

        <TableScroll maxHeight="70vh" className="mt-4">
          <div className="min-w-[900px]">
          <div className="sticky top-0 z-10 grid grid-cols-[1.5fr_1fr_1fr_1fr_0.8fr_auto] items-center gap-3 border-b border-border bg-secondary/95 px-4 py-2.5 font-mono text-[10px] uppercase tracking-wider text-muted-foreground backdrop-blur">
            <div>Name</div>
            <div>Slug</div>
            <div>Auth type</div>
            <div>Compat</div>
            <div className="text-right">Status</div>
            <div className="w-32 text-right">Actions</div>
          </div>
          <div className="divide-y divide-border">
            {filteredRows.map((p) => {
              const isOpen = expanded.has(p.slug);
              return (
                <div key={p.slug}>
                  <div
                    className="grid grid-cols-[1.5fr_1fr_1fr_1fr_0.8fr_auto] items-center gap-3 px-4 py-3 hover:bg-secondary/30"
                  >
                    <div className="flex items-center gap-2 min-w-0">
                      {p.configured ? (
                        <CheckCircle2 className="h-4 w-4 text-success" />
                      ) : (
                        <AlertCircle className="h-4 w-4 text-muted-foreground" />
                      )}
                      <span className="truncate text-sm font-medium">{p.name}</span>
                    </div>
                    <div className="font-mono text-xs text-muted-foreground">{p.slug}</div>
                    <div className="font-mono text-[11px] truncate">
                      {p.auth_type}
                    </div>
                    <div className="font-mono text-[11px]">{p.compat}</div>
                    <div className="text-right">
                      {p.configured ? (
                        <Badge className="bg-success/15 text-success hover:bg-success/15">
                          {p.credential_count > 0 ? `${p.credential_count} keys` : "env"}
                        </Badge>
                      ) : (
                        <Badge variant="outline" className="text-muted-foreground">
                          no key
                        </Badge>
                      )}
                    </div>
                    <div className="flex items-center justify-end gap-1">
                      <Button
                        size="sm"
                        variant="outline"
                        className="h-7"
                        onClick={() => toggleExpand(p.slug)}
                        title="Show models exposed by this provider"
                      >
                        {isOpen ? (
                          <ChevronDown className="h-3.5 w-3.5 mr-1" />
                        ) : (
                          <ChevronRight className="h-3.5 w-3.5 mr-1" />
                        )}
                        Models
                      </Button>
                      <Button
                        asChild
                        size="sm"
                        variant="outline"
                        className="h-7"
                        title="Add credential for this provider"
                      >
                        <Link to={`/credentials?provider=${encodeURIComponent(p.slug)}`}>
                          <KeyRound className="h-3.5 w-3.5 mr-1" /> Key
                        </Link>
                      </Button>
                      <Button
                        size="icon"
                        variant="ghost"
                        className="h-7 w-7"
                        aria-label={`Edit provider ${p.slug}`}
                        title={`Edit provider ${p.slug}`}
                        onClick={() => setEditing(p)}
                      >
                        <Pencil className="h-3.5 w-3.5" />
                      </Button>
                      <Button
                        size="icon"
                        variant="ghost"
                        className="h-7 w-7 text-destructive hover:text-destructive"
                        aria-label={`Delete provider ${p.slug}`}
                        title={`Delete provider ${p.slug}`}
                        onClick={async () => {
                          if (!confirm(`Delete provider "${p.slug}"? This also drops every credential for it.`)) return;
                          try {
                            await deleteMut.mutateAsync(p.slug);
                            toast.success(`Removed ${p.slug}`);
                          } catch (exc) {
                            toast.error(`Delete failed: ${(exc as Error).message}`);
                          }
                        }}
                      >
                        <Trash2 className="h-3.5 w-3.5" />
                      </Button>
                    </div>
                  </div>
                  {isOpen && (
                    <div className="border-t border-border bg-secondary/20 px-4 py-2">
                      <UpstreamModelsPanel
                        slug={p.slug}
                        enabled
                        onPick={(modelId) =>
                          navigate(
                            `/models?provider=${encodeURIComponent(p.slug)}&real=${encodeURIComponent(modelId)}`,
                          )
                        }
                      />
                    </div>
                  )}
                </div>
              );
            })}
            {filteredRows.length === 0 && (
              <div className="p-8 text-center text-sm text-muted-foreground">
                {allRows.length === 0
                  ? "No providers yet. Click \"New provider\" to add one."
                  : `No providers match “${search}”.`}
              </div>
            )}
          </div>
          </div>
        </TableScroll>
        </>
      )}

      <Dialog open={!!editing} onOpenChange={(o) => !o && setEditing(null)}>
        <DialogContent>
          <DialogHeader>
            <DialogTitle>Edit {editing?.slug}</DialogTitle>
            <DialogDescription>
              Update base_url, compat shape, env-key mapping or auth schema.
            </DialogDescription>
          </DialogHeader>
          {editing && <EditForm row={editing} onClose={() => setEditing(null)} />}
        </DialogContent>
      </Dialog>
    </PageContainer>
  );
}

function EditForm({ row, onClose }: { row: ProviderRow; onClose: () => void }) {
  const updateMut = useUpdateProvider(row.slug);
  return (
    <ProviderForm
      isEdit
      initial={{
        slug: row.slug,
        name: row.name,
        base_url: row.base_url ?? "",
        compat: row.compat,
        env_var: row.env_var ?? "",
        auth_type: row.auth_type,
        metadata: row.metadata ?? {},
      }}
      submitLabel="Save"
      onSubmit={async (f) => {
        try {
          await updateMut.mutateAsync({
            name: f.name,
            base_url: f.base_url || null,
            compat: f.compat,
            env_var: f.env_var || null,
            auth_type: f.auth_type,
            metadata: f.metadata,
          });
          toast.success("Provider updated");
          onClose();
        } catch (exc) {
          toast.error(`Update failed: ${(exc as Error).message}`);
        }
      }}
    />
  );
}
