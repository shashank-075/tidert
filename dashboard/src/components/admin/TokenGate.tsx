import { useCallback, useEffect, useRef, useState } from "react";
import { AlertCircle, KeyRound, Loader2 } from "lucide-react";
import { Button } from "@/components/ui/button";
import { Input } from "@/components/ui/input";
import { Label } from "@/components/ui/label";
import { BrandMark } from "@/components/admin/BrandMark";
import { appConfig } from "@/lib/appConfig";
import { api, GatewayApiError, getApiToken, setApiToken, SIGNED_OUT_EVENT } from "@/lib/api/client";
import { CALLBACK_PATH, finishSignIn, startSignIn } from "@/lib/oidc";
import { withBase } from "@/lib/base";

type Access = "checking" | "admin" | "not_admin" | "invalid" | "unreachable";

/** Asks the gateway whether the credential administers it: the gateway, not
 *  the browser, knows each issuer's roles. */
async function checkAccess(): Promise<Access> {
  try {
    await api("/admin/settings/runtime");
    return "admin";
  } catch (e) {
    if (e instanceof GatewayApiError) {
      if (e.status === 401) return "invalid";
      if (e.status === 403) return "not_admin";
    }
    return "unreachable";
  }
}

function Frame({ children }: { children: React.ReactNode }) {
  const { name } = appConfig().brand;
  return (
    <div className="grid min-h-screen place-items-center bg-background p-6">
      <div className="surface w-full max-w-sm rounded-xl border border-border p-6 shadow-sm">
        <div className="mb-6 flex items-center gap-3">
          <BrandMark className="h-10 w-10" />
          <div>
            <div className="text-base font-semibold tracking-tight">{name}</div>
            <div className="text-xs text-muted-foreground">{appConfig().brand.tagline}</div>
          </div>
        </div>
        {children}
      </div>
    </div>
  );
}

function Callback({ onDone }: { onDone: () => void }) {
  const [error, setError] = useState<string | null>(null);
  useEffect(() => {
    const oidc = appConfig().auth.oidc;
    if (!oidc) {
      setError("No identity provider is configured in config.json.");
      return;
    }
    finishSignIn(oidc, window.location.search)
      .then((token) => {
        setApiToken(token);
        window.history.replaceState({}, "", withBase(""));
        onDone();
      })
      .catch((e: Error) => setError(e.message));
  }, [onDone]);
  return (
    <Frame>
      {error ? (
        <div className="space-y-4">
          <p className="flex gap-2 text-sm text-destructive">
            <AlertCircle className="mt-0.5 h-4 w-4 shrink-0" /> {error}
          </p>
          <Button variant="outline" className="w-full" onClick={() => window.location.assign(withBase(""))}>
            Back to sign-in
          </Button>
        </div>
      ) : (
        <p className="flex items-center gap-2 text-sm text-muted-foreground">
          <Loader2 className="h-4 w-4 animate-spin" /> Signing you in…
        </p>
      )}
    </Frame>
  );
}

function codeInAddress(): string | null {
  if (typeof window === "undefined") return null;
  const match = /(?:^#|&)code=([A-Za-z0-9_-]+)/.exec(window.location.hash);
  return match ? match[1] : null;
}

function forgetCodeInAddress(): void {
  if (codeInAddress() === null) return;
  window.history.replaceState(window.history.state, "", window.location.pathname + window.location.search);
}

function LocalCode({ code, onDone, onCancel }: { code: string; onDone: () => void; onCancel: () => void }) {
  const [error, setError] = useState<string | null>(null);
  const started = useRef(false);
  useEffect(() => {
    if (started.current) return;
    started.current = true;
    forgetCodeInAddress();
    api<{ token: string }>("/admin/local-sign-in", { method: "POST", body: { code }, unauthenticated: true })
      .then((r) => {
        setApiToken(r.token);
        onDone();
      })
      .catch((e: Error) => setError(e.message));
  }, [code, onDone]);
  return (
    <Frame>
      {error ? (
        <div className="space-y-4">
          <p className="flex gap-2 text-sm text-destructive">
            <AlertCircle className="mt-0.5 h-4 w-4 shrink-0" /> {error}
          </p>
          <Button variant="outline" className="w-full" onClick={onCancel}>
            Back to sign-in
          </Button>
        </div>
      ) : (
        <p className="flex items-center gap-2 text-sm text-muted-foreground">
          <Loader2 className="h-4 w-4 animate-spin" /> Signing you in…
        </p>
      )}
    </Frame>
  );
}

function SignIn({ problem, onToken }: { problem: Access | null; onToken: (t: string) => void }) {
  const { auth } = appConfig();
  const [key, setKey] = useState("");
  const [error, setError] = useState<string | null>(null);
  const message =
    problem === "invalid"
      ? "This credential was refused or has expired."
      : problem === "not_admin"
        ? "This account is signed in but does not administer the gateway."
        : problem === "unreachable"
          ? "The gateway did not answer. Check gateway_url in config.json and the gateway's CORS settings."
          : null;
  return (
    <Frame>
      <div className="space-y-4">
        {(message || error) && (
          <p className="flex gap-2 text-sm text-destructive">
            <AlertCircle className="mt-0.5 h-4 w-4 shrink-0" /> {error || message}
          </p>
        )}
        {auth.oidc && (
          <Button
            className="w-full"
            onClick={() => startSignIn(auth.oidc!).catch((e: Error) => setError(e.message))}
          >
            {auth.oidc.label || "Sign in"}
          </Button>
        )}
        {auth.oidc && auth.admin_key && (
          <div className="flex items-center gap-3 text-xs text-muted-foreground">
            <div className="h-px flex-1 bg-border" /> or <div className="h-px flex-1 bg-border" />
          </div>
        )}
        {auth.admin_key && (
          <form
            className="space-y-2"
            onSubmit={(e) => {
              e.preventDefault();
              if (key.trim()) onToken(key.trim());
            }}
          >
            <Label htmlFor="admin-key">Admin key</Label>
            <Input
              id="admin-key"
              type="password"
              autoComplete="off"
              value={key}
              onChange={(e) => setKey(e.target.value)}
              placeholder="Paste the administrator key"
            />
            <Button type="submit" variant={auth.oidc ? "outline" : "default"} className="w-full gap-2">
              <KeyRound className="h-4 w-4" /> Sign in with the admin key
            </Button>
          </form>
        )}
        {!auth.oidc && !auth.admin_key && (
          <p className="text-sm text-muted-foreground">No sign-in method is enabled in config.json.</p>
        )}
      </div>
    </Frame>
  );
}

export function TokenGate({ children }: { children: React.ReactNode }) {
  const [token, setToken] = useState<string | null>(() => getApiToken());
  const [access, setAccess] = useState<Access | null>(null);
  const [problem, setProblem] = useState<Access | null>(null);
  const [localCode, setLocalCode] = useState<string | null>(codeInAddress);
  const onCallback = typeof window !== "undefined" && window.location.pathname === CALLBACK_PATH;

  const refresh = useCallback(() => setToken(getApiToken()), []);
  const localDone = useCallback(() => {
    setLocalCode(null);
    setToken(getApiToken());
  }, []);
  const localCancel = useCallback(() => setLocalCode(null), []);

  useEffect(() => {
    const out = () => setToken(null);
    window.addEventListener(SIGNED_OUT_EVENT, out);
    return () => window.removeEventListener(SIGNED_OUT_EVENT, out);
  }, []);

  useEffect(() => {
    if (!token) {
      setAccess(null);
      return;
    }
    setAccess("checking");
    checkAccess().then((a) => {
      if (a === "admin") {
        setAccess(a);
        setProblem(null);
        return;
      }
      setProblem(a);
      if (a !== "unreachable") setApiToken(null);
      setToken(null);
    });
  }, [token]);

  if (localCode) return <LocalCode code={localCode} onDone={localDone} onCancel={localCancel} />;
  if (onCallback && !token) return <Callback onDone={refresh} />;
  if (!token) {
    return (
      <SignIn
        problem={problem}
        onToken={(t) => {
          setApiToken(t);
          setToken(t);
        }}
      />
    );
  }
  if (access !== "admin") {
    return (
      <Frame>
        <p className="flex items-center gap-2 text-sm text-muted-foreground">
          <Loader2 className="h-4 w-4 animate-spin" /> Checking access…
        </p>
      </Frame>
    );
  }
  return <>{children}</>;
}
