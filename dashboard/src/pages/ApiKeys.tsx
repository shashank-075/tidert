import { useState } from "react";
import {
  Plus,
  Trash2,
  RefreshCw,
  Copy,
  Check,
  Key,
  Activity,
  AlertTriangle,
} from "lucide-react";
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
import { Badge } from "@/components/ui/badge";
import { Checkbox } from "@/components/ui/checkbox";
import { TableScroll } from "@/components/ui/table-scroll";
import { toast } from "@/components/ui/use-toast";
import {
  useApiKeys,
  useAdminApiKeys,
  useApiKeyStats,
  useCreateApiKey,
  useRevokeApiKey,
  useRotateApiKey,
  AVAILABLE_SCOPES,
  DEFAULT_SCOPES,
  type ApiKey,
  type ApiKeyCreated,
} from "@/lib/api/apiKeys";
import { GatewayApiError } from "@/lib/api/client";
import { Paged } from "@/components/admin/Paged";
import { AllApiKeys } from "@/components/admin/AllApiKeys";
import { TabbedCard, TabCount } from "@/components/admin/TabbedCard";

/**
 * /api-keys — personal API key management for the logged-in user.
 *
 * Mirrors what OpenAI / Anthropic offer their devs : list, create,
 * revoke, rotate, inspect usage of `sk-tide-*` tokens.
 *
 * Notable UX rules :
 *   - The full secret is shown EXACTLY ONCE, in a dedicated reveal
 *     dialog after Create / Rotate. Once dismissed it's gone.
 *   - The list never holds the secret in memory ; we display only the
 *     prefix so a screenshot of the page never leaks anything.
 *   - Revoke is instant (the gateway's APIKeyVerifier flushes its
 *     cache on DELETE) — no 60-second TTL surprise.
 */
export default function ApiKeys() {
  const { data: keys, isLoading, error } = useApiKeys();
  const all = useAdminApiKeys();
  const [tab, setTab] = useState("all");
  const [createOpen, setCreateOpen] = useState(false);
  const [revealed, setRevealed] = useState<ApiKeyCreated | null>(null);
  const [statsFor, setStatsFor] = useState<string | null>(null);

  const yours = error ? (
    <ErrorState err={error} />
  ) : isLoading ? (
    <Loading />
  ) : !keys || keys.length === 0 ? (
    <Empty onCreate={() => setCreateOpen(true)} />
  ) : (
    <Paged rows={keys}>{(pageRows) => (
        <TableScroll maxHeight="70vh">
          <table className="w-full text-sm">
            <thead className="sticky top-0 z-10 border-b border-border bg-muted/95 text-left font-mono text-[10px] uppercase tracking-wider text-muted-foreground backdrop-blur">
              <tr>
                <th className="px-4 py-3 min-w-[160px]">name</th>
                <th className="px-4 py-3 min-w-[220px]">prefix</th>
                <th className="px-4 py-3 min-w-[200px]">scopes</th>
                <th className="px-4 py-3 min-w-[140px]">last used</th>
                <th className="px-4 py-3 min-w-[140px]">expires</th>
                <th className="px-4 py-3 min-w-[160px] text-right">actions</th>
              </tr>
            </thead>
            <tbody className="divide-y divide-border">
              {pageRows.map((k) => (
                <KeyRow
                  key={k.id}
                  k={k}
                  onRotate={(secret) => setRevealed(secret)}
                  onStats={() => setStatsFor(k.id)}
                />
              ))}
            </tbody>
          </table>
        </TableScroll>
        )}</Paged>
  );

  if (error instanceof GatewayApiError && error.status === 404) {
    return (
      <PageContainer>
        <SectionHeader title="API Keys" description="The keys that call the gateway. A key you create belongs to you." />
        <div className="surface rounded-lg p-6 text-sm">
          <div className="font-medium">API keys are off on this gateway</div>
          <p className="mt-2 text-muted-foreground">
            Start the gateway with <code className="font-mono">TIDE_GATEWAY_API_KEYS_ENABLED=1</code> to create keys that call it.
          </p>
        </div>
      </PageContainer>
    );
  }

  return (
    <PageContainer>
      <SectionHeader
        title="API Keys"
        description="The keys that call the gateway. A key you create belongs to you."
        action={
          <Button onClick={() => setCreateOpen(true)}>
            <Plus className="mr-1 h-4 w-4" /> New key
          </Button>
        }
      />

      <TabbedCard
        label="API keys"
        value={tab}
        onValueChange={setTab}
        tabs={[
          {
            value: "all",
            label: "All keys",
            badge: all.data ? <TabCount value={all.data.length} /> : undefined,
            action: <span className="font-mono text-[11px] text-muted-foreground">everyone's keys, with 30-day usage</span>,
            content: <AllApiKeys />,
          },
          {
            value: "yours",
            label: "Your keys",
            badge: keys ? <TabCount value={keys.length} /> : undefined,
            action: <span className="font-mono text-[11px] text-muted-foreground">create, rotate and revoke</span>,
            content: yours,
          },
        ]}
      />

      {createOpen && (
        <CreateKeyDialog
          onClose={() => setCreateOpen(false)}
          onCreated={(secret) => {
            setCreateOpen(false);
            setRevealed(secret);
            setTab("yours");
          }}
        />
      )}

      {revealed && <RevealSecretDialog secret={revealed} onClose={() => setRevealed(null)} />}

      {statsFor && <StatsDialog keyId={statsFor} onClose={() => setStatsFor(null)} />}
    </PageContainer>
  );
}

function KeyRow({
  k,
  onRotate,
  onStats,
}: {
  k: ApiKey;
  onRotate: (secret: ApiKeyCreated) => void;
  onStats: () => void;
}) {
  const revoke = useRevokeApiKey();
  const rotate = useRotateApiKey();

  return (
    <tr className="hover:bg-muted/20">
      <td className="px-4 py-3 font-medium">{k.name || <span className="text-muted-foreground italic">unnamed</span>}</td>
      <td className="px-4 py-3 font-mono text-xs text-muted-foreground">{k.prefix}…</td>
      <td className="px-4 py-3">
        <div className="flex flex-wrap gap-1">
          {k.scopes.map((s) => (
            <Badge key={s} variant="secondary" className="font-mono text-[10px]">
              {s}
            </Badge>
          ))}
        </div>
      </td>
      <td className="px-4 py-3 text-xs text-muted-foreground">{formatRelative(k.last_used_at)}</td>
      <td className="px-4 py-3 text-xs text-muted-foreground">{formatAbsolute(k.expires_at)}</td>
      <td className="px-4 py-3 text-right">
        <div className="flex justify-end gap-1">
          <Button variant="ghost" size="sm" onClick={onStats} title="Show stats">
            <Activity className="h-4 w-4" />
          </Button>
          <Button
            variant="ghost"
            size="sm"
            title="Rotate (revoke + replace, same scopes)"
            onClick={async () => {
              if (
                !confirm(
                  `Rotate "${k.name || k.prefix}"? The old key keeps working for ≤60s then expires.`,
                )
              )
                return;
              try {
                const fresh = await rotate.mutateAsync(k.id);
                toast({ title: "Key rotated", description: fresh.prefix });
                onRotate(fresh);
              } catch (e) {
                toast({
                  title: "Rotate failed",
                  description: errMsg(e),
                  variant: "destructive",
                });
              }
            }}
          >
            <RefreshCw className="h-4 w-4" />
          </Button>
          <Button
            variant="ghost"
            size="sm"
            className="text-destructive hover:text-destructive"
            title="Revoke"
            onClick={async () => {
              if (!confirm(`Revoke "${k.name || k.prefix}"? This is permanent.`)) return;
              try {
                await revoke.mutateAsync(k.id);
                toast({ title: "Key revoked", description: k.prefix });
              } catch (e) {
                toast({ title: "Revoke failed", description: errMsg(e), variant: "destructive" });
              }
            }}
          >
            <Trash2 className="h-4 w-4" />
          </Button>
        </div>
      </td>
    </tr>
  );
}

// ── Create dialog ─────────────────────────────────────────────────

function CreateKeyDialog({
  onClose,
  onCreated,
}: {
  onClose: () => void;
  onCreated: (secret: ApiKeyCreated) => void;
}) {
  const [name, setName] = useState("");
  const [scopes, setScopes] = useState<string[]>(DEFAULT_SCOPES);
  const [expiresDays, setExpiresDays] = useState<string>("365");
  const create = useCreateApiKey();

  const submit = async () => {
    try {
      const days = expiresDays.trim() === "" ? undefined : Number(expiresDays);
      if (days !== undefined && (!Number.isFinite(days) || days < 0)) {
        toast({ title: "Invalid expiry", description: "Use 0 for never, or a positive number of days.", variant: "destructive" });
        return;
      }
      const secret = await create.mutateAsync({
        name: name.trim() || undefined,
        scopes: scopes.length > 0 ? scopes : undefined,
        expires_days: days,
      });
      onCreated(secret);
    } catch (e) {
      toast({ title: "Create failed", description: errMsg(e), variant: "destructive" });
    }
  };

  const toggleScope = (s: string) => {
    setScopes((cur) => (cur.includes(s) ? cur.filter((x) => x !== s) : [...cur, s]));
  };

  return (
    <Dialog open onOpenChange={(o) => !o && onClose()}>
      <DialogContent className="max-w-lg">
        <DialogHeader>
          <DialogTitle>New API key</DialogTitle>
          <DialogDescription>
            The token is shown ONCE on the next screen. Save it somewhere safe before closing.
          </DialogDescription>
        </DialogHeader>
        <div className="grid gap-4 py-2">
          <div className="grid gap-2">
            <Label htmlFor="name">Name (optional)</Label>
            <Input
              id="name"
              placeholder="e.g. CI laptop, prod-deploy, VS Code"
              value={name}
              onChange={(e) => setName(e.target.value)}
              maxLength={100}
            />
          </div>
          <div className="grid gap-2">
            <Label>Scopes</Label>
            <div className="grid grid-cols-1 gap-2 rounded-md border border-border p-3">
              {AVAILABLE_SCOPES.map((s) => (
                <label key={s.value} className="flex cursor-pointer items-start gap-2 text-sm">
                  <Checkbox
                    checked={scopes.includes(s.value)}
                    onCheckedChange={() => toggleScope(s.value)}
                    className="mt-0.5"
                  />
                  <div className="flex-1">
                    <span className="font-mono text-xs">{s.value}</span>
                    <span className="ml-2 text-muted-foreground">— {s.help}</span>
                  </div>
                </label>
              ))}
            </div>
            {scopes.length === 0 && (
              <p className="text-xs text-amber-600">
                Without scopes the key can still authenticate but will be refused on every gated endpoint.
              </p>
            )}
          </div>
          <div className="grid gap-2">
            <Label htmlFor="expires">Expires in (days)</Label>
            <Input
              id="expires"
              placeholder="365"
              value={expiresDays}
              onChange={(e) => setExpiresDays(e.target.value)}
            />
            <p className="text-xs text-muted-foreground">
              0 = never expires. Default 365. Max 5 years.
            </p>
          </div>
        </div>
        <DialogFooter>
          <Button variant="ghost" onClick={onClose}>
            Cancel
          </Button>
          <Button onClick={submit} disabled={create.isPending}>
            {create.isPending ? "Creating…" : "Create"}
          </Button>
        </DialogFooter>
      </DialogContent>
    </Dialog>
  );
}

// ── Reveal-secret dialog ─────────────────────────────────────────

function RevealSecretDialog({
  secret,
  onClose,
}: {
  secret: ApiKeyCreated;
  onClose: () => void;
}) {
  const [copied, setCopied] = useState(false);
  const copy = async () => {
    try {
      await navigator.clipboard.writeText(secret.token);
      setCopied(true);
      setTimeout(() => setCopied(false), 1500);
    } catch {
      toast({ title: "Copy failed", description: "Browser blocked clipboard access.", variant: "destructive" });
    }
  };

  return (
    <Dialog open onOpenChange={(o) => !o && onClose()}>
      <DialogContent className="max-w-lg">
        <DialogHeader>
          <DialogTitle className="flex items-center gap-2">
            <Key className="h-5 w-5" />
            {secret.replaces_key_id ? "Key rotated" : "Key created"}
          </DialogTitle>
          <DialogDescription>
            <span className="block">
              Copy this token NOW. Once you close this dialog it's gone forever and the only way
              to recover access is to rotate or create another key.
            </span>
          </DialogDescription>
        </DialogHeader>
        <div className="rounded-md border border-amber-500/30 bg-amber-500/5 p-3 text-xs text-amber-700 dark:text-amber-300">
          <AlertTriangle className="mr-1.5 inline h-3.5 w-3.5 align-text-bottom" />
          Treat this token like a password. Anyone with it can act as you on the gateway.
        </div>
        <div className="space-y-2">
          <Label>Your new API key</Label>
          <div className="flex items-stretch gap-2">
            <code className="flex-1 select-all break-all rounded-md bg-muted p-3 font-mono text-xs">
              {secret.token}
            </code>
            <Button variant="outline" onClick={copy} size="sm" className="self-start">
              {copied ? (
                <>
                  <Check className="mr-1 h-3.5 w-3.5" /> copied
                </>
              ) : (
                <>
                  <Copy className="mr-1 h-3.5 w-3.5" /> copy
                </>
              )}
            </Button>
          </div>
          {secret.name && (
            <p className="text-xs text-muted-foreground">
              Name: <span className="font-mono">{secret.name}</span>
            </p>
          )}
          <p className="text-xs text-muted-foreground">
            Scopes: <span className="font-mono">{secret.scopes.join(", ")}</span>
          </p>
          {secret.expires_at && (
            <p className="text-xs text-muted-foreground">
              Expires: <span className="font-mono">{formatAbsolute(secret.expires_at)}</span>
            </p>
          )}
        </div>
        <DialogFooter>
          <Button onClick={onClose}>I saved it — close</Button>
        </DialogFooter>
      </DialogContent>
    </Dialog>
  );
}

// ── Stats dialog ─────────────────────────────────────────────────

function StatsDialog({ keyId, onClose }: { keyId: string; onClose: () => void }) {
  const { data, isLoading, error } = useApiKeyStats(keyId);
  return (
    <Dialog open onOpenChange={(o) => !o && onClose()}>
      <DialogContent className="max-w-xl">
        <DialogHeader>
          <DialogTitle>API key stats - 30 day window</DialogTitle>
          <DialogDescription>
            Total calls and tokens consumed by this key over the last 30 days.
          </DialogDescription>
        </DialogHeader>
        {isLoading ? (
          <Loading />
        ) : error ? (
          <ErrorState err={error} />
        ) : data ? (
          <div className="space-y-3">
            <div className="grid grid-cols-3 gap-3 text-sm">
              <Stat label="calls" value={data.total_calls.toLocaleString()} />
              <Stat label="tokens" value={data.total_tokens.toLocaleString()} />
              <Stat label="cost (USD)" value={`$${data.total_cost_usd.toFixed(4)}`} />
            </div>
            <Paged rows={data.by_provider}>{(pageRows) => (
            <div className="rounded-md border border-border">
              <table className="w-full text-sm">
                <thead className="bg-muted/40 text-left font-mono text-[10px] uppercase tracking-wider text-muted-foreground">
                  <tr>
                    <th className="px-3 py-2">provider</th>
                    <th className="px-3 py-2 text-right">calls</th>
                    <th className="px-3 py-2 text-right">tokens</th>
                    <th className="px-3 py-2 text-right">cost</th>
                  </tr>
                </thead>
                <tbody className="divide-y divide-border">
                  {data.by_provider.length === 0 ? (
                    <tr>
                      <td colSpan={4} className="px-3 py-6 text-center text-muted-foreground">
                        No calls in the last 30 days.
                      </td>
                    </tr>
                  ) : (
                    pageRows.map((p) => (
                      <tr key={p.provider}>
                        <td className="px-3 py-2 font-mono text-xs">{p.provider}</td>
                        <td className="px-3 py-2 text-right">{p.calls.toLocaleString()}</td>
                        <td className="px-3 py-2 text-right">{p.total_tokens.toLocaleString()}</td>
                        <td className="px-3 py-2 text-right">${p.total_cost_usd.toFixed(4)}</td>
                      </tr>
                    ))
                  )}
                </tbody>
              </table>
            </div>
            )}</Paged>
          </div>
        ) : null}
        <DialogFooter>
          <Button variant="ghost" onClick={onClose}>
            Close
          </Button>
        </DialogFooter>
      </DialogContent>
    </Dialog>
  );
}

function Stat({ label, value }: { label: string; value: string }) {
  return (
    <div className="rounded-md border border-border bg-muted/30 p-3">
      <div className="font-mono text-[10px] uppercase tracking-wider text-muted-foreground">{label}</div>
      <div className="mt-1 text-lg font-semibold tabular-nums">{value}</div>
    </div>
  );
}

// ── Empty / Loading / Error states ────────────────────────────────

function Empty({ onCreate }: { onCreate: () => void }) {
  return (
    <div className="surface flex flex-col items-center gap-3 rounded-lg p-12 text-center">
      <Key className="h-10 w-10 text-muted-foreground" />
      <div className="text-base font-medium">No API keys yet</div>
      <p className="max-w-md text-sm text-muted-foreground">
        Create your first <span className="font-mono">sk-tide-*</span> token to authenticate
        programmatic requests without juggling a JWT.
      </p>
      <Button onClick={onCreate}>
        <Plus className="mr-1 h-4 w-4" /> Create your first key
      </Button>
    </div>
  );
}

function Loading() {
  return (
    <div className="surface flex items-center gap-2 rounded-lg p-6 text-sm text-muted-foreground">
      <div className="h-3 w-3 animate-pulse rounded-full bg-muted-foreground" />
      Loading API keys…
    </div>
  );
}

function ErrorState({ err }: { err: unknown }) {
  return (
    <div className="surface rounded-lg border border-destructive/30 bg-destructive/5 p-4 text-sm text-destructive">
      <div className="font-medium">Failed to load API keys</div>
      <div className="mt-1 font-mono text-xs">{errMsg(err)}</div>
    </div>
  );
}

// ── Helpers ───────────────────────────────────────────────────────

function errMsg(e: unknown): string {
  if (e instanceof GatewayApiError) {
    if (typeof e.detail === "string") return `${e.status}: ${e.detail}`;
    if (e.detail && typeof e.detail === "object" && "reason" in e.detail)
      return `${e.status}: ${(e.detail as { reason: string }).reason}`;
    return `${e.status}: ${JSON.stringify(e.detail)}`;
  }
  return e instanceof Error ? e.message : String(e);
}

function formatAbsolute(ts: string | null): string {
  if (!ts) return "—";
  try {
    return new Date(ts).toLocaleDateString();
  } catch {
    return ts;
  }
}

function formatRelative(ts: string | null): string {
  if (!ts) return "never";
  try {
    const then = new Date(ts).getTime();
    const diff = Date.now() - then;
    if (diff < 60_000) return "just now";
    if (diff < 3_600_000) return `${Math.floor(diff / 60_000)} min ago`;
    if (diff < 86_400_000) return `${Math.floor(diff / 3_600_000)} h ago`;
    return `${Math.floor(diff / 86_400_000)} d ago`;
  } catch {
    return ts;
  }
}
