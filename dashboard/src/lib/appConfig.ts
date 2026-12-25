/**
 * Runtime configuration, read from /config.json before the app renders, so
 * one build serves any gateway and any brand: edit the file, reload.
 */
import { withBase } from "@/lib/base";

export interface OidcConfig {
  /** The identity provider's issuer URL; its discovery document is read. */
  issuer: string;
  /** The dashboard's public client id at that provider (PKCE, no secret). */
  client_id: string;
  /** Scopes asked for. */
  scopes?: string;
  /** API audience, for providers that issue access tokens per audience. */
  audience?: string;
  /** Button text, e.g. "Sign in with Acme". */
  label?: string;
}

export interface AppConfig {
  /** The gateway's base URL. Empty means the dashboard's own origin. */
  gateway_url: string;
  brand: {
    name: string;
    /** Under the name on the sign-in screen and in the sidebar. */
    tagline?: string;
    /** Logo shown in the sidebar and on sign-in; none shows the initial. */
    logo_url?: string;
    favicon_url?: string;
    /** Main colour, as #rrggbb. */
    accent?: string;
  };
  auth: {
    /** Sign in by pasting the gateway's admin key. */
    admin_key: boolean;
    /** Sign in with the developer's identity provider. */
    oidc?: OidcConfig;
  };
}

export const defaultConfig: AppConfig = {
  gateway_url: "",
  brand: { name: "Gateway", tagline: "Administration" },
  auth: { admin_key: true },
};

let current: AppConfig = defaultConfig;

export function appConfig(): AppConfig {
  return current;
}

export function mergeConfig(raw: unknown): AppConfig {
  const r = (raw && typeof raw === "object" ? raw : {}) as Partial<AppConfig>;
  const oidc = r.auth?.oidc;
  return {
    gateway_url: typeof r.gateway_url === "string" ? r.gateway_url : defaultConfig.gateway_url,
    brand: { ...defaultConfig.brand, ...(r.brand ?? {}) },
    auth: {
      admin_key: r.auth?.admin_key ?? defaultConfig.auth.admin_key,
      oidc: oidc && oidc.issuer && oidc.client_id ? oidc : undefined,
    },
  };
}

/** Reads config.json beside the app; a missing or broken file keeps the defaults. */
export async function loadAppConfig(): Promise<AppConfig> {
  try {
    const resp = await fetch(withBase("config.json"), { cache: "no-store" });
    if (resp.ok) current = mergeConfig(await resp.json());
  } catch {
    current = defaultConfig;
  }
  return current;
}

/** #rrggbb to the "h s% l%" form the theme's CSS variables use. */
export function hexToHslVar(hex: string): string | null {
  const m = /^#?([0-9a-f]{2})([0-9a-f]{2})([0-9a-f]{2})$/i.exec(hex.trim());
  if (!m) return null;
  const [r, g, b] = [m[1], m[2], m[3]].map((h) => parseInt(h, 16) / 255);
  const max = Math.max(r, g, b);
  const min = Math.min(r, g, b);
  const l = (max + min) / 2;
  let h = 0;
  let s = 0;
  if (max !== min) {
    const d = max - min;
    s = l > 0.5 ? d / (2 - max - min) : d / (max + min);
    if (max === r) h = (g - b) / d + (g < b ? 6 : 0);
    else if (max === g) h = (b - r) / d + 2;
    else h = (r - g) / d + 4;
    h *= 60;
  }
  return `${Math.round(h)} ${Math.round(s * 100)}% ${Math.round(l * 100)}%`;
}

/** Applies the brand: page title, favicon, main colour. */
export function applyBrand(cfg: AppConfig): void {
  document.title = cfg.brand.name;
  if (cfg.brand.favicon_url) {
    let link = document.querySelector<HTMLLinkElement>("link[rel='icon']");
    if (!link) {
      link = document.createElement("link");
      link.rel = "icon";
      document.head.appendChild(link);
    }
    link.href = cfg.brand.favicon_url;
  }
  const hsl = cfg.brand.accent ? hexToHslVar(cfg.brand.accent) : null;
  if (hsl) {
    document.documentElement.style.setProperty("--primary", hsl);
    document.documentElement.style.setProperty("--ring", hsl);
  }
}
