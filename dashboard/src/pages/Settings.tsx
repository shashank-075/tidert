import { useMemo, useState } from "react";
import { Settings as SettingsIcon, Lock, Save, RotateCcw, Activity } from "lucide-react";
import { PageContainer, SectionHeader } from "@/components/admin/Primitives";
import { Button } from "@/components/ui/button";
import { Input } from "@/components/ui/input";
import { Label } from "@/components/ui/label";
import { Switch } from "@/components/ui/switch";
import { Badge } from "@/components/ui/badge";
import { toast } from "@/components/ui/use-toast";
import {
  useRuntimeSettings,
  useUpdateRuntimeSetting,
  type RuntimeFlag,
  type SensitiveFlag,
} from "@/lib/api/settings";

/**
 * Operator settings. Lists every operational feature flag with its
 * current value and a short description.
 *
 * Phase A: read-only. The flag value comes from env vars + the
 * gateway lifespan; toggling here just re-renders. The backend
 * exposes ``live_override_enabled=false`` so this page hides the
 * save buttons and shows a "restart required" reminder.
 *
 * Phase B (later): when the backend reports
 * ``live_override_enabled=true``, the toggles persist via PUT and
 * take effect on the next request - no restart.
 *
 * Sensitive values (database URLs, JWKS, Redis URLs) are surfaced
 * with a redacted preview only - never the secret itself.
 */
const GROUP_LABELS: Record<string, string> = {
  pricing: "Pricing",
  cache: "Response cache",
  failover: "Cross-provider failover",
  truncate: "Auto-truncation",
  quota: "Quota enforcement",
  core: "Core",
};

const GROUP_BLURBS: Record<string, string> = {
  pricing:
    "What your users pay on top of what the providers charge. Each model can override it on the Models page.",
  cache:
    "Per-request opt-in via the X-Runtime-Cache: enabled header. Hard 5ms timeout on lookup; broken Redis = silent miss.",
  failover:
    "Walks priority-ordered routes for the same alias on retriable upstream errors. Saturation cap spills load to next route.",
  truncate:
    "Mode 1 rejects oversized requests with a clean 413 instead of forwarding to the provider. Mode 2 head-drops oldest messages on a fallback whose context is smaller than the request.",
  quota:
    "Per-user quota enforcement. Off = no pre-call check, no post-call record, no event row.",
  core:
    "Core wiring. Surfaced for visibility only - changing these requires a gateway restart.",
};

export default function SettingsPage() {
  const settings = useRuntimeSettings();
  const live = !!settings.data?.live_override_enabled;

  const flagsByGroup = useMemo(() => {
    const out: Record<string, RuntimeFlag[]> = {};
    for (const f of settings.data?.flags ?? []) {
      (out[f.group] ||= []).push(f);
    }
    return out;
  }, [settings.data]);

  const sensitiveByGroup = useMemo(() => {
    const out: Record<string, SensitiveFlag[]> = {};
    for (const s of settings.data?.sensitive ?? []) {
      (out[s.group] ||= []).push(s);
    }
    return out;
  }, [settings.data]);

  const allGroups = Array.from(
    new Set([...Object.keys(flagsByGroup), ...Object.keys(sensitiveByGroup)]),
  );

  return (
    <PageContainer>
      <SectionHeader
        title="Settings"
        description={
          live
            ? "Live mode: changes take effect on the next request, no restart."
            : "Read-only: set by environment variables, applied at restart."
        }
        action={
          <Badge variant={live ? "default" : "secondary"} className="gap-1">
            {live ? <Activity className="h-3 w-3" /> : <Lock className="h-3 w-3" />}
            {live ? "live override" : "restart-only"}
          </Badge>
        }
      />

      {settings.isLoading && (
        <div className="text-sm text-muted-foreground">Loading...</div>
      )}

      {settings.error && (
        <div className="text-sm text-destructive">
          Failed to load settings.
        </div>
      )}

      <div className="space-y-8">
        {allGroups.map((group) => {
          const flags = flagsByGroup[group] || [];
          const sensitive = sensitiveByGroup[group] || [];
          return (
            <section key={group} className="rounded-lg border border-border/40 bg-card/30 p-5">
              <header className="mb-4">
                <div className="font-mono text-[10px] uppercase tracking-[0.18em] text-muted-foreground">
                  group
                </div>
                <h3 className="text-lg font-semibold tracking-tight">
                  {GROUP_LABELS[group] || group}
                </h3>
                <p className="mt-1 text-xs text-muted-foreground">
                  {GROUP_BLURBS[group] || ""}
                </p>
              </header>

              <div className="grid gap-3 md:grid-cols-2">
                {flags.map((flag) => (
                  <FlagRow key={flag.key} flag={flag} live={live} />
                ))}
                {sensitive.map((s) => (
                  <SensitiveRow key={s.key} flag={s} />
                ))}
              </div>
            </section>
          );
        })}
      </div>
    </PageContainer>
  );
}

// ── Flag row (boolean / int / float / str) ───────────────────────────────────

function FlagRow({ flag, live }: { flag: RuntimeFlag; live: boolean }) {
  const [draft, setDraft] = useState<RuntimeFlag["value"]>(flag.value);
  const dirty = draft !== flag.value;
  const update = useUpdateRuntimeSetting();
  // Defaults to TRUE for back-compat: flags without explicit
  // `implemented` are assumed wired. Gateway-go ships the field
  // explicitly for every flag in the surfaced list.
  const wired = flag.implemented !== false;
  const editable = live && wired;

  const onSave = async () => {
    try {
      await update.mutateAsync({ key: flag.key, value: draft });
      toast({
        title: "Saved",
        description: `${flag.label} = ${String(draft)}`,
      });
    } catch (e) {
      toast({
        title: "Save failed",
        description: (e as Error).message || "unknown error",
        variant: "destructive",
      });
    }
  };

  return (
    <div className="rounded-md border border-border/30 bg-background/40 p-3">
      <div className="mb-1 flex items-start justify-between gap-2">
        <div className="min-w-0">
          <div className="flex items-center gap-2">
            <Label htmlFor={flag.key} className="text-sm font-medium">
              {flag.label}
            </Label>
            {flag.restart_required && (
              <Badge variant="secondary" className="gap-1 font-mono text-[9px]">
                <RotateCcw className="h-2.5 w-2.5" />
                restart required
              </Badge>
            )}
            {!wired && (
              <Badge
                variant="outline"
                className="gap-1 border-warning/40 text-warning font-mono text-[9px]"
                title="The gateway-go runtime does not read this flag yet. Toggling persists to DB but has no effect at request time."
              >
                not wired
              </Badge>
            )}
          </div>
          <p className="mt-0.5 text-xs text-muted-foreground">{flag.description}</p>
          {flag.restart_required && flag.restart_reason && (
            <p className="mt-0.5 font-mono text-[10px] text-amber-500/80">
              {flag.restart_reason}
            </p>
          )}
        </div>
        <code className="shrink-0 rounded bg-muted px-1.5 py-0.5 font-mono text-[10px] text-muted-foreground">
          {flag.key}
        </code>
      </div>

      <div className="mt-2 flex items-center justify-between gap-3">
        {flag.kind === "bool" ? (
          <Switch
            id={flag.key}
            checked={!!draft}
            onCheckedChange={(c) => setDraft(c)}
            disabled={!editable}
          />
        ) : flag.kind === "int" || flag.kind === "float" ? (
          <Input
            id={flag.key}
            type="number"
            step={flag.kind === "float" ? "0.1" : "1"}
            value={String(draft ?? 0)}
            onChange={(e) => setDraft(Number(e.target.value))}
            min={flag.min}
            max={flag.max}
            disabled={!editable}
            className="h-8 max-w-[180px] font-mono text-xs"
          />
        ) : (
          <Input
            id={flag.key}
            value={String(draft ?? "")}
            onChange={(e) => setDraft(e.target.value)}
            disabled={!editable}
            className="h-8 max-w-[260px] font-mono text-xs"
          />
        )}

        {editable && dirty && (
          <div className="flex items-center gap-1">
            <Button
              size="sm"
              variant="ghost"
              onClick={() => setDraft(flag.value)}
              className="h-7 px-2"
            >
              <RotateCcw className="h-3 w-3" />
            </Button>
            <Button
              size="sm"
              onClick={onSave}
              disabled={update.isPending}
              className="h-7 gap-1 px-2"
            >
              <Save className="h-3 w-3" />
              save
            </Button>
          </div>
        )}
      </div>
    </div>
  );
}

// ── Sensitive row (read-only, redacted preview) ──────────────────────

function SensitiveRow({ flag }: { flag: SensitiveFlag }) {
  return (
    <div className="rounded-md border border-border/30 bg-background/40 p-3">
      <div className="mb-1 flex items-start justify-between gap-2">
        <div className="min-w-0">
          <Label className="text-sm font-medium">{flag.label}</Label>
          <p className="mt-0.5 text-xs text-muted-foreground">{flag.description}</p>
        </div>
        <code className="shrink-0 rounded bg-muted px-1.5 py-0.5 font-mono text-[10px] text-muted-foreground">
          {flag.key}
        </code>
      </div>
      <div className="mt-2 flex items-center justify-between gap-3">
        <Badge variant={flag.configured ? "default" : "outline"} className="gap-1">
          <Lock className="h-3 w-3" />
          {flag.configured ? "configured" : "empty"}
        </Badge>
        {flag.preview && (
          <code className="font-mono text-[11px] text-muted-foreground">
            {flag.preview}
          </code>
        )}
      </div>
    </div>
  );
}
