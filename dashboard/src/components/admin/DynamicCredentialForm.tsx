/**
 * Renders a credential form whose fields come from the provider's
 * ``auth_schema``. Every secret field uses a password input; the
 * gateway never echoes the value back, so editing means re-pasting.
 *
 * Used by:
 *  - the "New credential" dialog (creates a ``secret_data`` payload)
 *  - the "Rotate credential" dialog (same shape, different endpoint)
 */
import { useEffect, useMemo, useRef, useState } from "react";
import { ExternalLink, FileUp, Github, KeyRound } from "lucide-react";
import { Button } from "@/components/ui/button";
import { DialogFooter } from "@/components/ui/dialog";
import { Input } from "@/components/ui/input";
import { Label } from "@/components/ui/label";
import { toast } from "sonner";
import type { AuthFieldSpec, ProviderRow } from "@/lib/api/config";
import { safeExternalHref } from "@/lib/safeHref";
import { DeviceFlowDialog } from "./DeviceFlowDialog";

type Props = {
  provider: ProviderRow | null;
  initialValues?: Record<string, string>;
  submitLabel: string;
  busy?: boolean;
  // The label currently in the parent form - we hand it to the
  // device-flow dialog so the resulting credential is filed under
  // the same name the operator typed.
  label?: string;
  onSubmit: (secretData: Record<string, string>) => Promise<void> | void;
  // Called when an end-to-end OAuth flow finishes; the credential is
  // already persisted server-side, so the parent should close its
  // dialog + refresh the list rather than calling onSubmit.
  onAutoConnected?: (credentialId: string) => void;
};

export function DynamicCredentialForm({
  provider,
  initialValues = {},
  submitLabel,
  busy = false,
  label = "",
  onSubmit,
  onAutoConnected,
}: Props) {
  // Defensive: `auth_schema` SHOULD be an array per the gateway's contract,
  // but a stale provider row (NULL → {} fallback) or a Python gateway
  // returning a non-array shape would crash `.map` / `.every`. Coerce to []
  // when it's not an array so the form gracefully shows the "use API
  // directly" message instead of error-bounding the page.
  //
  // Default field synthesis: when the provider declares `auth_type=api_key`
  // but ships an EMPTY auth_schema (very common for openai-compatible
  // providers that were registered without an explicit field list),
  // synthesize a single "api_key" field instead of showing the dead-end
  // "use the API directly" message. This was the source of the
  // "I cannot add a key for opencode_zen / openai-compatible" bug.
  const fields: AuthFieldSpec[] = useMemo(() => {
    const raw = provider?.auth_schema;
    if (Array.isArray(raw) && raw.length > 0) return raw;
    // Simple single-secret auth flavours: synthesize one "api_key" input.
    // Anything else (oauth2, claude_code, github_copilot, vertex_ai,
    // multi_field, mTLS) has its own dedicated UI path; empty schema
    // there is a real misconfiguration.
    const simpleAuth = !provider?.auth_type
      || provider.auth_type === "api_key"
      || provider.auth_type === "bearer";
    if (provider && simpleAuth) {
      return [
        {
          name: "api_key",
          label: "API key",
          kind: "secret",
          secret: true,
          required: true,
        } as AuthFieldSpec,
      ];
    }
    return Array.isArray(raw) ? raw : [];
  }, [provider]);
  const [values, setValues] = useState<Record<string, string>>(() => ({
    ...Object.fromEntries(fields.map((f) => [f.name, initialValues[f.name] ?? ""])),
  }));
  const [oauthOpen, setOauthOpen] = useState(false);
  const fileRef = useRef<HTMLInputElement | null>(null);

  // Reset when provider changes (e.g. user picks a different provider).
  useEffect(() => {
    setValues(
      Object.fromEntries(fields.map((f) => [f.name, initialValues[f.name] ?? ""]))
    );
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [provider?.slug]);

  const isReady = fields.every((f) => !f.required || (values[f.name] ?? "").trim().length > 0);

  if (!provider) {
    return (
      <div className="text-sm text-muted-foreground p-4">
        Pick a provider above to see its credential fields.
      </div>
    );
  }

  if (fields.length === 0) {
    return (
      <div className="text-sm text-muted-foreground p-4">
        Provider <code className="font-mono">{provider.slug}</code> uses{" "}
        <code className="font-mono">{provider.auth_type}</code> auth which
        accepts free-form fields. Use the API directly for custom payloads.
      </div>
    );
  }

  const isCopilot = provider.auth_type === "github_copilot";
  const isClaudeCode = provider.auth_type === "claude_code";
  const isVertex = provider.auth_type === "vertex_ai";
  const apiKeyUrl =
    typeof provider.metadata?.api_key_url === "string"
      ? (provider.metadata.api_key_url as string)
      : null;

  const tryImportVertexJson = async (file: File) => {
    try {
      const text = await file.text();
      const json = JSON.parse(text);
      if (!json.private_key || !json.client_email) {
        toast.error("File parsed but no private_key/client_email - is this really a service-account JSON?");
        return;
      }
      const projectId = String(json.project_id ?? "");
      setValues((v) => ({
        ...v,
        project_id: projectId || v.project_id || "",
        service_account_json: text.trim(),
      }));
      toast.success("Service-account JSON imported - set the region and click Save");
    } catch (exc) {
      toast.error(`Could not parse the JSON file: ${(exc as Error).message}`);
    }
  };

  const tryImportClaudeCodeFile = async (file: File) => {
    try {
      const text = await file.text();
      const json = JSON.parse(text);
      const oauth = json.claudeAiOauth ?? json;
      const access = String(oauth.accessToken ?? oauth.access_token ?? "");
      const refresh = String(oauth.refreshToken ?? oauth.refresh_token ?? "");
      const expires = String(oauth.expiresAt ?? oauth.expires_at ?? "0");
      if (!access) {
        toast.error("File parsed but no accessToken found.");
        return;
      }
      setValues((v) => ({
        ...v,
        access_token: access,
        refresh_token: refresh,
        expires_at: expires,
      }));
      toast.success("Tokens imported - review and click Save");
    } catch (exc) {
      toast.error(`Could not parse ~/.claude/.credentials.json: ${(exc as Error).message}`);
    }
  };

  return (
    <div className="grid gap-4">
      <div className="text-xs text-muted-foreground">
        Auth type: <code className="font-mono">{provider.auth_type}</code> on{" "}
        <code className="font-mono">{provider.slug}</code>. {fields.length} field(s).
      </div>

      {isCopilot && (
        <div className="rounded-md border border-border bg-secondary/40 px-3 py-3 grid gap-2">
          <div className="text-xs">
            <span className="font-medium">Recommended:</span> let the gateway run
            the OAuth dance for you. The tokens are stored encrypted; the
            background loop refreshes them so the credential never expires.
          </div>
          <Button
            type="button"
            size="sm"
            variant="default"
            disabled={!label}
            onClick={() => setOauthOpen(true)}
            title={!label ? "Type a label above first" : ""}
          >
            <Github className="h-3.5 w-3.5 mr-1.5" />
            Login with GitHub
          </Button>
          {!label && (
            <div className="text-[11px] text-muted-foreground">
              Type a label above first (e.g. "Production"), then click Login.
            </div>
          )}
        </div>
      )}

      {isClaudeCode && (
        <div className="rounded-md border border-border bg-secondary/40 px-3 py-3 grid gap-2">
          <div className="text-xs">
            <span className="font-medium">Quick import:</span> drop your{" "}
            <code className="font-mono">~/.claude/.credentials.json</code>{" "}
            here - the gateway extracts the OAuth tokens and the refresh
            loop will keep them fresh from then on.
          </div>
          <input
            ref={fileRef}
            type="file"
            accept=".json,application/json"
            className="hidden"
            onChange={(e) => {
              const f = e.target.files?.[0];
              if (f) tryImportClaudeCodeFile(f);
              e.target.value = "";
            }}
          />
          <Button
            type="button"
            size="sm"
            variant="default"
            onClick={() => fileRef.current?.click()}
          >
            <FileUp className="h-3.5 w-3.5 mr-1.5" />
            Import from .credentials.json
          </Button>
        </div>
      )}

      {isVertex && (
        <div className="rounded-md border border-border bg-secondary/40 px-3 py-3 grid gap-2">
          <div className="text-xs">
            <span className="font-medium">Quick import:</span> drop the
            service-account JSON you downloaded from{" "}
            <a
              href="https://console.cloud.google.com/iam-admin/serviceaccounts"
              target="_blank"
              rel="noreferrer"
              className="underline"
            >
              GCP Console &rarr; IAM &rarr; Service accounts
            </a>
            . We'll fill in <code className="font-mono">project_id</code>{" "}
            and stash the full key for SigV4-style signing.
          </div>
          <input
            ref={fileRef}
            type="file"
            accept=".json,application/json"
            className="hidden"
            onChange={(e) => {
              const f = e.target.files?.[0];
              if (f) tryImportVertexJson(f);
              e.target.value = "";
            }}
          />
          <Button
            type="button"
            size="sm"
            variant="default"
            onClick={() => fileRef.current?.click()}
          >
            <FileUp className="h-3.5 w-3.5 mr-1.5" />
            Import service-account JSON
          </Button>
        </div>
      )}

      {safeExternalHref(apiKeyUrl) && !isCopilot && !isClaudeCode && !isVertex && (
        <div className="rounded-md border border-border bg-secondary/40 px-3 py-2 flex items-center justify-between gap-2">
          <div className="text-xs text-muted-foreground">
            No key yet? Grab one from {provider?.name}'s console.
          </div>
          <Button asChild type="button" size="sm" variant="outline">
            <a href={safeExternalHref(apiKeyUrl)!} target="_blank" rel="noopener noreferrer">
              <ExternalLink className="h-3.5 w-3.5 mr-1.5" />
              Get an API key
            </a>
          </Button>
        </div>
      )}

      {fields.map((f) => (
        <div key={f.name}>
          <Label className="text-xs">
            {f.label}
            {f.required ? "" : <span className="opacity-60"> (optional)</span>}
          </Label>
          <Input
            type={f.secret ? "password" : "text"}
            autoComplete="off"
            spellCheck={false}
            value={values[f.name] ?? ""}
            onChange={(e) =>
              setValues((v) => ({ ...v, [f.name]: e.target.value }))
            }
            placeholder={
              f.kind === "datetime"
                ? "1700000000"
                : f.kind === "url"
                ? "https://example.com/oauth/token"
                : f.secret
                ? "secret value"
                : "value"
            }
            className="font-mono text-xs"
          />
        </div>
      ))}
      <DialogFooter>
        <Button
          disabled={busy || !isReady}
          onClick={async () => {
            const trimmed = Object.fromEntries(
              Object.entries(values).map(([k, v]) => [k, (v ?? "").trim()]),
            );
            await onSubmit(trimmed);
          }}
        >
          {busy ? "Saving..." : submitLabel}
        </Button>
      </DialogFooter>

      {isCopilot && (
        <DeviceFlowDialog
          open={oauthOpen}
          onClose={() => setOauthOpen(false)}
          onSuccess={(credentialId) => {
            toast.success("GitHub Copilot credential created");
            setOauthOpen(false);
            onAutoConnected?.(credentialId);
          }}
          config={{
            kind: "copilot",
            targetProviderSlug: provider.slug,
            targetLabel: label || "Default",
          }}
        />
      )}
    </div>
  );
}
