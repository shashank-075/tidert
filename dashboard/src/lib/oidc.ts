/**
 * Sign-in with the developer's identity provider: OpenID Connect,
 * authorization code with PKCE, as a public client (no secret in the
 * browser). Works with any provider that publishes a discovery document.
 */
import type { OidcConfig } from "@/lib/appConfig";
import { withBase } from "@/lib/base";

export const CALLBACK_PATH = withBase("auth/callback");

const STATE_KEY = "gateway_oidc_state";

interface Discovery {
  authorization_endpoint: string;
  token_endpoint: string;
}

async function discover(issuer: string): Promise<Discovery> {
  const url = `${issuer.replace(/\/$/, "")}/.well-known/openid-configuration`;
  const resp = await fetch(url);
  if (!resp.ok) throw new Error(`the identity provider's discovery document did not load (${resp.status})`);
  const d = (await resp.json()) as Partial<Discovery>;
  if (!d.authorization_endpoint || !d.token_endpoint) throw new Error("the discovery document has no authorization or token endpoint");
  return d as Discovery;
}

function base64url(bytes: Uint8Array): string {
  let s = "";
  bytes.forEach((b) => (s += String.fromCharCode(b)));
  return btoa(s).replace(/\+/g, "-").replace(/\//g, "_").replace(/=+$/, "");
}

function randomString(): string {
  const b = new Uint8Array(32);
  crypto.getRandomValues(b);
  return base64url(b);
}

async function challenge(verifier: string): Promise<string> {
  const digest = await crypto.subtle.digest("SHA-256", new TextEncoder().encode(verifier));
  return base64url(new Uint8Array(digest));
}

function redirectUri(): string {
  return `${window.location.origin}${CALLBACK_PATH}`;
}

/** Sends the browser to the identity provider. */
export async function startSignIn(cfg: OidcConfig): Promise<void> {
  const d = await discover(cfg.issuer);
  const verifier = randomString();
  const state = randomString();
  sessionStorage.setItem(STATE_KEY, JSON.stringify({ state, verifier }));
  const q = new URLSearchParams({
    response_type: "code",
    client_id: cfg.client_id,
    redirect_uri: redirectUri(),
    scope: cfg.scopes || "openid profile email",
    state,
    code_challenge: await challenge(verifier),
    code_challenge_method: "S256",
  });
  if (cfg.audience) q.set("audience", cfg.audience);
  window.location.assign(`${d.authorization_endpoint}?${q}`);
}

/** Finishes the sign-in on the callback page and returns the token to send. */
export async function finishSignIn(cfg: OidcConfig, search: string): Promise<string> {
  const params = new URLSearchParams(search);
  const err = params.get("error");
  if (err) throw new Error(params.get("error_description") || err);
  const code = params.get("code");
  const saved = JSON.parse(sessionStorage.getItem(STATE_KEY) || "null") as { state: string; verifier: string } | null;
  sessionStorage.removeItem(STATE_KEY);
  if (!code || !saved || params.get("state") !== saved.state) {
    throw new Error("the sign-in answer does not match the request; start again");
  }
  const d = await discover(cfg.issuer);
  const resp = await fetch(d.token_endpoint, {
    method: "POST",
    headers: { "Content-Type": "application/x-www-form-urlencoded" },
    body: new URLSearchParams({
      grant_type: "authorization_code",
      code,
      redirect_uri: redirectUri(),
      client_id: cfg.client_id,
      code_verifier: saved.verifier,
    }),
  });
  const body = (await resp.json().catch(() => ({}))) as { access_token?: string; id_token?: string; error_description?: string; error?: string };
  if (!resp.ok) throw new Error(body.error_description || body.error || `token exchange failed (${resp.status})`);
  const token = isJwt(body.access_token) ? body.access_token : body.id_token;
  if (!token) throw new Error("the identity provider returned no token the gateway can verify");
  return token;
}

function isJwt(t?: string): t is string {
  return !!t && t.split(".").length === 3;
}
