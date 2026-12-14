# Security policy

## Reporting a vulnerability

Report it privately through GitHub: **Security → Report a vulnerability** on
this repository, or by mail to security@tidert.dev. Do not open a public issue.

Include the version or commit, the configuration that matters (without
secrets) and the steps to reproduce. You get an answer within 5 working days.

## Supported versions

Fixes land on `main` and in the next release. Run the latest release.

## Running a daemon safely

- A daemon without authentication (or in `auth.dev_mode`) belongs to whoever
  reaches it: it refuses to start on anything but a loopback address.
- On a server with authentication, agent commands run in a `bwrap` sandbox.
  Without `bwrap` they are refused.
- Only administrators install apps from a path of the server or have the
  daemon download an app's tools.
- Users of a trusted host application (`auth.issuers`) are namespaced, and the
  claims of their tokens give them no right on the daemon unless
  `trust_claims` is set. Their tokens are never forwarded.
- Keep secrets out of config files: every setting can come from a `TIDE_`
  environment variable.
