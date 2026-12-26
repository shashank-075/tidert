/**
 * UpstreamModelsPanel - lazy-loaded list of models a provider's API
 * exposes (live introspection via the gateway's
 * /admin/providers/{slug}/upstream-models endpoint).
 *
 * Used in two places:
 *   1. Providers page - expandable per row so the operator can
 *      inspect what's available without leaving the catalogue.
 *   2. Models page (Add form) - same data backs the datalist
 *      autocomplete so picking a real_model_id is one click.
 *
 * Click a model id to copy it to the clipboard (handy when porting
 * to the Add Model form). Cached 5 min via react-query.
 */
import { useMemo, useState } from "react";
import { AlertTriangle, Copy, Loader2, Plus } from "lucide-react";
import { toast } from "sonner";
import { useUpstreamModels } from "@/lib/api/config";
import { Input } from "@/components/ui/input";

const FRIENDLY_REASONS: Record<string, string> = {
  no_active_credential:
    "No active credential for this provider yet. Add one on the Credentials page.",
  credential_unreadable:
    "Credential is encrypted with a different master key (rotation? wrong env?).",
  bedrock_uses_sigv4:
    "AWS Bedrock requires SigV4-signed requests; not supported by the live fetcher. Manual entry only.",
  vertex_uses_sa_json:
    "Vertex AI uses a service-account JSON; the upstream catalogue isn't a simple GET. Manual entry only.",
  azure_per_deployment:
    "Azure OpenAI exposes models per-deployment, not as a single list. Manual entry only.",
  no_base_url:
    "No base_url configured for this OpenAI-compat provider.",
  non_json:
    "Provider returned a non-JSON response.",
  unexpected_shape:
    "Provider response did not match the expected shape.",
};

export function UpstreamModelsPanel({
  slug,
  enabled = true,
  compact = false,
  onPick,
}: {
  slug: string;
  /** Defer the network call until the parent really needs it (e.g.
   *  when the row gets expanded). */
  enabled?: boolean;
  /** Tighter spacing for inline use in dialogs / forms. */
  compact?: boolean;
  /** When set, every row shows an extra "+" button — clicking it
   *  fires this callback (typically: navigate to the Add Model
   *  form with the id and provider pre-filled). The default
   *  click-to-copy behavior is preserved. */
  onPick?: (modelId: string) => void;
}) {
  const q = useUpstreamModels(slug, enabled);
  const [filter, setFilter] = useState("");

  const rows = q.data?.rows ?? [];
  const reason = q.data?.reason;
  const filtered = useMemo(() => {
    const needle = filter.trim().toLowerCase();
    if (!needle) return rows;
    return rows.filter(
      (m) =>
        m.id.toLowerCase().includes(needle) ||
        (m.display_name ?? "").toLowerCase().includes(needle),
    );
  }, [rows, filter]);

  if (!enabled) {
    return null;
  }

  if (q.isLoading) {
    return (
      <div className="flex items-center gap-2 px-3 py-2 text-xs text-muted-foreground">
        <Loader2 className="h-3 w-3 animate-spin" />
        Loading models from {slug}…
      </div>
    );
  }

  if (q.isError) {
    return (
      <div className="flex items-start gap-2 px-3 py-2 text-xs text-destructive">
        <AlertTriangle className="mt-0.5 h-3 w-3" />
        <span>{(q.error as Error).message}</span>
      </div>
    );
  }

  if (rows.length === 0) {
    return (
      <div className="px-3 py-2 text-xs text-muted-foreground">
        {reason
          ? FRIENDLY_REASONS[reason] ?? `Could not fetch upstream models (${reason}).`
          : "No models returned by this provider."}
      </div>
    );
  }

  const copy = async (id: string) => {
    try {
      await navigator.clipboard.writeText(id);
      toast.success(`Copied “${id}”`);
    } catch {
      toast.error("Clipboard unavailable");
    }
  };

  const containerCls = compact
    ? "flex flex-col gap-1.5 px-2 pt-2 pb-2"
    : "flex flex-col gap-2 px-3 pt-3 pb-3";

  return (
    <div className={containerCls}>
      <div className="flex items-center gap-2">
        <Input
          type="search"
          placeholder={`Filter ${rows.length} models…`}
          value={filter}
          onChange={(e) => setFilter(e.target.value)}
          className="h-8 text-xs"
        />
        <span className="shrink-0 text-xs tabular-nums text-muted-foreground">
          {filter ? `${filtered.length}/${rows.length}` : `${rows.length}`}
        </span>
      </div>
      <div
        className={
          (compact ? "max-h-[180px]" : "max-h-[260px]") +
          " flex flex-col gap-0.5 overflow-y-auto rounded-md border border-border"
        }
      >
        {filtered.map((m) => (
          <div
            key={m.id}
            className="group flex items-center justify-between gap-2 px-2.5 py-1.5 transition-colors hover:bg-secondary/40"
          >
            <button
              type="button"
              onClick={() => void copy(m.id)}
              className="flex min-w-0 flex-1 flex-col text-left"
              title="Click to copy model id"
            >
              <span className="truncate font-mono text-xs">
                {m.id}
              </span>
              {m.display_name && m.display_name !== m.id && (
                <span className="truncate text-xs text-muted-foreground">
                  {m.display_name}
                </span>
              )}
            </button>
            <div className="flex shrink-0 items-center gap-0.5 opacity-0 transition-opacity group-hover:opacity-100">
              {onPick && (
                <button
                  type="button"
                  onClick={() => onPick(m.id)}
                  className="rounded-md p-1 hover:bg-secondary/60"
                  title="Add as gateway model alias"
                >
                  <Plus className="h-3 w-3" />
                </button>
              )}
              <button
                type="button"
                onClick={() => void copy(m.id)}
                className="rounded-md p-1 hover:bg-secondary/60"
                title="Copy model id"
              >
                <Copy className="h-3 w-3" />
              </button>
            </div>
          </div>
        ))}
        {filtered.length === 0 && (
          <div className="px-2.5 py-2 text-xs text-muted-foreground">
            No model id matches “{filter}”.
          </div>
        )}
      </div>
      <p className="text-xs text-muted-foreground">
        {onPick
          ? "Click + to add as alias · click row to copy · cached 5 min"
          : "Click a row to copy the model id · cached 5 min · live data"}
      </p>
    </div>
  );
}
