---
id: dashboard
title: "The dashboard: open it, sign in, put your brand on it"
sidebar_label: Dashboard
---

# The dashboard

The dashboard is the gateway's admin page: providers, keys, models, routing,
spend and traces. It comes in two forms that read the same settings:

| Form | Where it runs | When to use it |
| --- | --- | --- |
| Served by the gateway | `http://<gateway>/dashboard/`, inside the `tide-gateway` binary | On your machine, or anywhere you run the binary without Docker. |
| The Docker image | `ghcr.io/tidert/dashboard`, its own address (`8080` in the quickstart) | Docker and Kubernetes deployments, behind your own domain. |

## Open the dashboard served by the gateway

`TIDE_GATEWAY_DASHBOARD` decides when the gateway serves it:

| Value | Effect |
| --- | --- |
| `auto` (default) | Served only when the gateway listens on this machine alone: `127.0.0.1`, `::1` or `localhost`. |
| `on` | Always served, also on a gateway open to the network. |
| `off` | Never served. |

So a gateway started with `TIDE_GATEWAY_ADDR=127.0.0.1:8002` shows it at
`http://127.0.0.1:8002/dashboard/`, and one listening on `:8002` does not until
you set `on`. The page sends a strict Content Security Policy and cannot be
framed by another site.

This dashboard is on the gateway's own origin, so it needs no
`TIDE_GATEWAY_CORS_ALLOW_ORIGINS` entry.

## Sign in

The sign-in screen offers what `config.json` enables:

- **The admin key**, `TIDE_GATEWAY_ADMIN_KEY`, pasted once per tab. The tab
  forgets it when it closes.
- **Your identity provider** (OIDC). Trust it in
  `TIDE_GATEWAY_AUTH_ISSUERS`; its users are administrators when their token
  carries an admin role. Each issuer reads its roles from `roles_claim`
  (default `roles`, a dotted path such as `realm_access.roles` works) and
  counts `admin_roles` as administrators (default `["admin"]`).
- **A one-time link**, on a gateway that listens on this machine alone: no key
  is typed into the browser. See
  [A one-time sign-in link](./access.md#a-one-time-sign-in-link-on-this-machine).

## Put your brand on it

With no brand set, the dashboard shows TideRT: its mark, its name, "Gateway"
under it, and its tab icon. To show your own, give the dashboard a
`config.json`:

```json
{
  "gateway_url": "",
  "brand": {
    "name": "Acme AI",
    "tagline": "Model console",
    "logo_url": "https://acme.example/brand/mark.svg",
    "favicon_url": "https://acme.example/brand/favicon.svg",
    "accent": "#7c3aed"
  },
  "auth": {
    "admin_key": true
  }
}
```

| Key | Effect | Default |
| --- | --- | --- |
| `brand.name` | Shown in the sidebar, on the sign-in and in the browser tab. | `TideRT` |
| `brand.tagline` | The line under the name. | `Gateway` |
| `brand.logo_url` | The square mark beside the name, shown at 32 px in the sidebar and 40 px on the sign-in. | The TideRT mark while the name is TideRT; otherwise the first letter of your name. |
| `brand.favicon_url` | The browser tab icon. | The TideRT mark while the name is TideRT; otherwise the browser's default. |
| `brand.accent` | The main colour (buttons, active items), as `#rrggbb`. | The TideRT blue. |
| `brand.docs_url` | Where the "Docs" link beside each page's description points, an `https:` address; each page adds its own path, such as `/models-and-routing#routing`. | The TideRT docs while the name is TideRT; otherwise no link. |
| `gateway_url` | The gateway to call. Empty means the page's own origin. | Empty |
| `auth.admin_key` | Offer sign-in with the admin key. | `true` |
| `auth.oidc` | Offer sign-in with your identity provider: `issuer`, `client_id`, and optionally `scopes`, `audience`, `label`. Left incomplete, it is not shown. | Not shown |

A key left out or left empty takes its default. As soon as you set your own
`name`, the TideRT mark and tab icon are no longer used: without your own
`logo_url`, the first letter of your name is shown instead.

### On the dashboard served by the gateway

Point `TIDE_GATEWAY_DASHBOARD_CONFIG` at the file:

```bash
TIDE_GATEWAY_DASHBOARD_CONFIG=/etc/tide/dashboard.json tide-gateway
```

The gateway reads the file at every visit: edit it and reload the page, no
restart. A file that cannot be read gives the page a `500` instead of a
silent fallback.

The gateway serves only the dashboard's own files, so the logo and the tab
icon must be an `https://` address or a `data:` URL such as
`data:image/svg+xml;base64,…`. The page's security policy refuses any other
source.

### On the Docker image

Set the brand with environment variables, no rebuild:

| Variable | Key |
| --- | --- |
| `BRAND_NAME` | `brand.name` |
| `BRAND_TAGLINE` | `brand.tagline` |
| `BRAND_LOGO_URL` | `brand.logo_url` |
| `BRAND_FAVICON_URL` | `brand.favicon_url` |
| `BRAND_ACCENT` | `brand.accent` |
| `BRAND_DOCS_URL` | `brand.docs_url` |
| `GATEWAY_URL` | `gateway_url` |
| `AUTH_ADMIN_KEY` | `auth.admin_key` (`false` hides it) |
| `OIDC_ISSUER`, `OIDC_CLIENT_ID`, `OIDC_SCOPES`, `OIDC_AUDIENCE`, `OIDC_LABEL` | `auth.oidc` |

In the quickstart, put your files in `deploy/quickstart/brand/`. The image
serves that folder at `/brand/`, so `BRAND_LOGO_URL=/brand/logo.svg` works.
Or mount your own `config.json` read-only over
`/usr/share/nginx/html/config.json` (with `:ro`): the image then keeps it and
ignores the variables. A writable file is rewritten at start as soon as one
variable is set.
