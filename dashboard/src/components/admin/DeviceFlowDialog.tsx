/**
 * Server-driven OAuth device-flow dialog.
 *
 * The gateway runs the upstream OAuth dance on its side; this UI is
 * the client surface: kick off the flow, show the user_code with
 * one-click copy + auto-open browser, poll status until connected.
 *
 * Mirrors the daemon's existing GitHub Copilot dialog so the UX feels
 * the same on both surfaces.
 *
 * Phases:
 *   - starting:   POST /start, waiting for response
 *   - waiting:    flow live, polling /status every interval seconds
 *   - connected:  upstream returned a token; credential_id available
 *   - expired:    user didn't authorize in time
 *   - error:      upstream rejected (access_denied, etc.)
 */
import { useEffect, useRef, useState } from "react";
import {
  Check, Copy, ExternalLink, Github, Loader2, RefreshCw, X,
} from "lucide-react";
import { Button } from "@/components/ui/button";
import { Dialog, DialogContent, DialogDescription, DialogHeader, DialogTitle } from "@/components/ui/dialog";
import {
  type DeviceFlowStart,
  type DeviceFlowStatus,
  forgetDeviceFlow,
  pollDeviceFlow,
  startCopilotDeviceFlow,
  startOAuth2DeviceFlow,
} from "@/lib/api/config";
import { safeExternalHref } from "@/lib/safeHref";

type Kind =
  | { kind: "copilot"; targetProviderSlug: string; targetLabel: string }
  | {
      kind: "oauth2";
      targetProviderSlug: string;
      targetLabel: string;
      deviceCodeUrl: string;
      tokenEndpoint: string;
      clientId: string;
      scope?: string;
    };

type Phase =
  | { kind: "starting" }
  | { kind: "waiting"; flow: DeviceFlowStart; deadline: number }
  | { kind: "connected"; credentialId: string }
  | { kind: "error"; message: string }
  | { kind: "expired" };

export function DeviceFlowDialog({
  open,
  onClose,
  onSuccess,
  config,
}: {
  open: boolean;
  onClose: () => void;
  onSuccess: (credentialId: string) => void;
  config: Kind;
}) {
  const [phase, setPhase] = useState<Phase>({ kind: "starting" });
  const [copied, setCopied] = useState(false);
  const [secondsLeft, setSecondsLeft] = useState(0);
  const cancelledRef = useRef(false);

  // Start flow when dialog opens.
  useEffect(() => {
    if (!open) return;
    cancelledRef.current = false;
    setPhase({ kind: "starting" });
    setCopied(false);
    (async () => {
      try {
        let flow: DeviceFlowStart;
        if (config.kind === "copilot") {
          flow = await startCopilotDeviceFlow({
            label: config.targetLabel,
            target_provider_slug: config.targetProviderSlug,
          });
        } else {
          flow = await startOAuth2DeviceFlow({
            label: config.targetLabel,
            provider_slug: config.targetProviderSlug,
            device_code_url: config.deviceCodeUrl,
            token_endpoint: config.tokenEndpoint,
            client_id: config.clientId,
            scope: config.scope,
          });
        }
        if (cancelledRef.current) return;
        const deadline = Date.now() + flow.expires_in * 1000;
        setPhase({ kind: "waiting", flow, deadline });
        setSecondsLeft(flow.expires_in);
        // Best-effort: open the verification URL in a new tab. Some
        // browsers block popups outside a click handler so we also
        // render an explicit link below as a fallback.
        try {
          const safeUri = safeExternalHref(flow.verification_uri);
          if (safeUri) {
            window.open(safeUri, "_blank", "noopener,noreferrer");
          }
        } catch {
          /* ignore */
        }
      } catch (exc) {
        if (cancelledRef.current) return;
        setPhase({
          kind: "error",
          message: `Could not start the flow: ${(exc as Error).message}`,
        });
      }
    })();
    return () => {
      cancelledRef.current = true;
    };
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [open]);

  // Poll loop.
  useEffect(() => {
    if (phase.kind !== "waiting") return;
    const flow = phase.flow;
    const deadline = phase.deadline;
    let cancelled = false;
    let consecutiveFails = 0;

    const tick = async () => {
      if (cancelled) return;
      const remaining = Math.max(0, Math.floor((deadline - Date.now()) / 1000));
      setSecondsLeft(remaining);
      if (remaining <= 0) {
        setPhase({ kind: "expired" });
        return;
      }
      let status: DeviceFlowStatus | null = null;
      try {
        status = await pollDeviceFlow(flow.state);
        consecutiveFails = 0;
      } catch (exc) {
        consecutiveFails++;
        if (consecutiveFails >= 3) {
          setPhase({
            kind: "error",
            message: `Lost contact with the gateway: ${(exc as Error).message}`,
          });
          return;
        }
      }
      if (cancelled) return;
      if (status) {
        if (status.status === "connected" && status.credential_id) {
          setPhase({ kind: "connected", credentialId: status.credential_id });
          onSuccess(status.credential_id);
          return;
        }
        if (status.status === "expired") {
          setPhase({ kind: "expired" });
          return;
        }
        if (status.status === "error") {
          setPhase({
            kind: "error", message: status.error || "Upstream rejected the flow.",
          });
          return;
        }
      }
      setTimeout(tick, Math.max(2, flow.interval) * 1000);
    };
    setTimeout(tick, Math.max(2, flow.interval) * 1000);
    return () => {
      cancelled = true;
    };
  }, [phase, onSuccess]);

  const close = async () => {
    if (phase.kind === "waiting") {
      try {
        await forgetDeviceFlow(phase.flow.state);
      } catch {
        /* best effort */
      }
    }
    onClose();
  };

  const restart = () => {
    setPhase({ kind: "starting" });
    setCopied(false);
    // Reuses the open=true effect.
  };

  return (
    <Dialog open={open} onOpenChange={(o) => !o && close()}>
      <DialogContent className="sm:max-w-md">
        <DialogHeader>
          <DialogTitle className="flex items-center gap-2">
            {config.kind === "copilot" ? (
              <Github className="h-5 w-5" />
            ) : (
              <ExternalLink className="h-5 w-5" />
            )}
            <span>
              Connect{" "}
              <code className="font-mono text-sm">{config.targetProviderSlug}</code>
            </span>
          </DialogTitle>
          <DialogDescription>
            Authorize the gateway to access this provider via OAuth device
            flow. Follow the verification URL on a second device.
          </DialogDescription>
        </DialogHeader>

        {phase.kind === "starting" && (
          <div className="flex items-center gap-3 py-6">
            <Loader2 className="h-5 w-5 animate-spin text-muted-foreground" />
            <span className="text-sm text-muted-foreground">
              Initiating the OAuth flow with the upstream...
            </span>
          </div>
        )}

        {phase.kind === "waiting" && (
          <div className="grid gap-4 py-2">
            <div className="text-sm text-muted-foreground">
              <p>
                A new tab opened on{" "}
                {safeExternalHref(phase.flow.verification_uri) ? (
                  <a
                    href={safeExternalHref(phase.flow.verification_uri)!}
                    target="_blank"
                    rel="noopener noreferrer"
                    className="underline"
                  >
                    {phase.flow.verification_uri}
                  </a>
                ) : (
                  <span className="font-mono">{phase.flow.verification_uri}</span>
                )}
                . Type the code below to authorize the gateway:
              </p>
            </div>
            <div className="flex items-center justify-between gap-3 rounded-lg border border-border bg-secondary/40 px-4 py-3">
              <code className="font-mono text-2xl tracking-[0.5em] font-semibold">
                {phase.flow.user_code}
              </code>
              <Button
                size="sm"
                variant="outline"
                onClick={async () => {
                  try {
                    await navigator.clipboard.writeText(phase.flow.user_code);
                    setCopied(true);
                    setTimeout(() => setCopied(false), 1500);
                  } catch {
                    /* clipboard blocked - leave UX as-is */
                  }
                }}
              >
                {copied ? (
                  <>
                    <Check className="h-3.5 w-3.5 mr-1" /> Copied
                  </>
                ) : (
                  <>
                    <Copy className="h-3.5 w-3.5 mr-1" /> Copy
                  </>
                )}
              </Button>
            </div>
            <div className="flex items-center justify-between gap-2 text-xs text-muted-foreground">
              <span className="flex items-center gap-1.5">
                <Loader2 className="h-3.5 w-3.5 animate-spin" />
                Polling every {phase.flow.interval}s...
              </span>
              <span className="font-mono tabular-nums">
                Expires in {Math.floor(secondsLeft / 60)}:
                {String(secondsLeft % 60).padStart(2, "0")}
              </span>
            </div>
          </div>
        )}

        {phase.kind === "connected" && (
          <div className="grid gap-3 py-4 text-center">
            <Check className="h-10 w-10 text-success mx-auto" />
            <div className="text-sm font-medium">Connected!</div>
            <div className="text-xs text-muted-foreground">
              Credential id <code className="font-mono">{phase.credentialId.slice(0, 12)}...</code>{" "}
              stored. The gateway will keep the token fresh automatically.
            </div>
          </div>
        )}

        {phase.kind === "expired" && (
          <div className="grid gap-3 py-4 text-center">
            <X className="h-10 w-10 text-warning mx-auto" />
            <div className="text-sm font-medium">Code expired</div>
            <div className="text-xs text-muted-foreground">
              The 15-minute window passed before the upstream confirmed
              authorization. Click below to restart.
            </div>
            <Button onClick={restart} variant="outline">
              <RefreshCw className="h-3.5 w-3.5 mr-1" /> Restart
            </Button>
          </div>
        )}

        {phase.kind === "error" && (
          <div className="grid gap-3 py-4 text-center">
            <X className="h-10 w-10 text-destructive mx-auto" />
            <div className="text-sm font-medium">{phase.message}</div>
            <Button onClick={restart} variant="outline">
              <RefreshCw className="h-3.5 w-3.5 mr-1" /> Try again
            </Button>
          </div>
        )}
      </DialogContent>
    </Dialog>
  );
}
