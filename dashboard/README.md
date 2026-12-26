# Gateway dashboard

The administration console of the TideRT gateway: providers and their
keys, models and their prices, your margin, plans, quotas, wallets, users,
usage and costs, diagnostics.

One build serves any gateway and any brand: everything that changes from
one installation to the next is read at startup from `config.json`.

## Run it

```bash
npm install
npm run dev        # http://localhost:8080
npm run build      # type-checks, then builds to dist/
npm test
```

Serve `dist/` from any static host. The host must send every unknown path
to `index.html` (the dashboard routes in the browser) and must not cache
`config.json`.

## config.json

Edit `public/config.json` (or `dist/config.json` after a build) and reload.

```json
{
  "gateway_url": "https://gateway.example.com",
  "brand": {
    "name": "Acme AI",
    "logo_url": "/my-logo.svg",
    "favicon_url": "/my-favicon.png",
    "accent": "#4f46e5"
  },
  "auth": {
    "admin_key": true,
    "oidc": {
      "issuer": "https://id.example.com",
      "client_id": "gateway-dashboard",
      "scopes": "openid profile email",
      "audience": "",
      "label": "Sign in with Acme"
    }
  }
}
```

| Key | Meaning |
|---|---|
| `gateway_url` | The gateway's address. Empty: the dashboard's own origin. |
| `brand.name` | Shown in the sidebar, the sign-in and the browser tab; TideRT by default. |
| `brand.tagline` | Under the name; "Gateway" by default. |
| `brand.logo_url` | Your logo. Left empty, TideRT shows its mark; another name shows its first letter, never the TideRT mark. |
| `brand.favicon_url` | The browser tab icon; the TideRT mark while the name is TideRT. |
| `brand.accent` | Main colour, `#rrggbb`. |
| `brand.docs_url` | Base of the "Docs" link on each page, `https:` only; the TideRT docs while the name is TideRT, no link otherwise. |
| `auth.admin_key` | Offer sign-in with the gateway's admin key. |
| `auth.oidc` | Offer sign-in with your identity provider. Left empty, it is not shown. |

Put your logo and favicon next to `config.json` (in `public/`) or point to
any URL.

### In a container

The image writes `config.json` at start from environment variables, so a
rebrand needs no rebuild: `GATEWAY_URL`, `BRAND_NAME`, `BRAND_TAGLINE`,
`BRAND_LOGO_URL`, `BRAND_FAVICON_URL`, `BRAND_ACCENT`, `AUTH_ADMIN_KEY`
(true or false) and `OIDC_ISSUER`, `OIDC_CLIENT_ID`, `OIDC_SCOPES`,
`OIDC_AUDIENCE`, `OIDC_LABEL`. With none of them set, the file in the
image is kept; a `config.json` mounted read-only is never overwritten.
Mount your logo under `/usr/share/nginx/html/brand/` and set
`BRAND_LOGO_URL=/brand/logo.svg`.

## Signing in

The gateway decides who administers it; the dashboard only asks it.

**With the admin key.** Start the gateway with
`TIDE_GATEWAY_ADMIN_KEY` set to a random secret of 32 characters or
more (`openssl rand -hex 32`) and paste it on the sign-in screen. It lasts
for the browser tab.

**With your identity provider** (Auth0, Clerk, Keycloak, Okta, Supabase,
Google, Microsoft, any OpenID Connect provider):

1. Register the dashboard at your provider as a public client using the
   authorization code flow with PKCE (no client secret), with the redirect
   URI `https://<dashboard>/auth/callback`.
2. Fill `auth.oidc` in `config.json`.
3. Tell the gateway to trust that provider and who administers it:

   ```bash
   TIDE_GATEWAY_AUTH_ISSUERS='[{
     "issuer": "https://id.example.com",
     "jwks_url": "https://id.example.com/.well-known/jwks.json",
     "audience": "",
     "roles_claim": "roles",
     "admin_roles": ["admin"]
   }]'
   ```

   `roles_claim` is where your provider puts roles: a claim name
   (`https://acme.com/roles` for Auth0) or a dotted path
   (`realm_access.roles` for Keycloak). Users holding one of `admin_roles`
   administer the gateway; everyone else is refused.

The gateway must allow the dashboard's origin:
`TIDE_GATEWAY_CORS_ALLOW_ORIGINS=https://<dashboard>`.

## Users

Accounts live at your identity provider. The gateway keeps the users it
has served, with the email and name their tokens carried; the Users page
shows them with their plan, quotas, wallet and usage, and can assign plans.

## Prices

Each model carries the prices you set: per token (input, output, cache),
long-prompt tiers, per web search, per audio minute, your margin and
whether a call costs what the provider reported or your prices.

Checking them against public price lists is optional and off by default:
the gateway contacts nothing until you set
`TIDE_GATEWAY_PRICE_CATALOGS=on` (LiteLLM and OpenRouter), one of
them, or your own mirror (`name=litellm:https://...`). Once on, Models
shows a Check prices button and a warning when a price differs; a model
is only compared with what its own provider publishes, and a price only
changes on the models you select.
