# Licensing

TideRT is open source under the [Apache License 2.0](LICENSE): use it, embed it, modify it, sell what you build with it and host it for others, with no restriction. Only the enterprise features, kept apart, are under a separate licence.

## What each part is under

| Part | Where | Licence |
|---|---|---|
| Runtime, harness, gateway, dashboard, module SDK, CLI and clients, examples | every directory | [Apache-2.0](LICENSE) |
| Enterprise features | every `ee/` directory, every file whose name contains `.ee.`, every test file whose name ends in `.ee_test.go` | [TideRT Enterprise License](LICENSE_EE.md) |

Third-party components bundled with TideRT keep their own licences: see [NOTICE](NOTICE).

The open-source part is complete on its own: it builds, runs in production and passes its tests with every enterprise file removed. Reliability, security and performance are never held back for the enterprise edition.

## What is in the enterprise features

Today:

- **Billing and products** (`gateway/ee/billing`, `gateway/ee/products`, `gateway/ee/billingapi`): charge your own customers through Stripe, sell plans, top-ups and per-product subscriptions, follow unpaid invoices.
- **Margins** (`gateway/ee/margin`, the margin fields of the dashboard): bill models above or below what the providers charge, with a gateway-wide margin or one per model.
- **Evaluation runs** (`gateway/ee/evals`, `gateway/ee/evalsapi`, `tided eval` and `tided eval-runner`, the Replays page of the dashboard in `dashboard/src/ee`): replay a whole dataset on a new model, prompt or runtime version and compare it message by message.

Everything else is Apache-2.0, including the quota engine, plans, limits, spend caps, prepaid balances, traces, alerts, datasets, replaying a single conversation (`tided replay`), experiments, routing, caching and the audit timeline.

**Earlier versions.** v0.2.0 and earlier were published with the runtime, the harness and the gateway under FSL-1.1-ALv2 and the dashboard under Apache-2.0. Versions after v0.2.0 up to v0.4.2 were published with the runtime, the harness, the gateway and the dashboard under the PolyForm Shield License 1.0.0. A copy of those versions is under the licence it came with; every later version is under the licences above.

## Questions people ask

**Can my company run TideRT in production, for free?** Yes, everything under Apache-2.0, commercial use included.

**Can I offer TideRT as a hosted service?** Yes. Apache-2.0 allows it. The name "TideRT" and its logo stay ours: see [TRADEMARKS.md](TRADEMARKS.md).

**Can I modify it and keep my changes private?** Yes. You do not have to publish your changes.

**Can I write and sell my own modules, connectors or tools?** Yes.

**What do the enterprise features need?** You may read them and try them in development. Using them in production needs a TideRT Enterprise subscription. See [LICENSE_EE.md](LICENSE_EE.md).

**How do I build without the enterprise features?** Delete every `ee/` directory and every `*.ee.*` and `*.ee_test.go` file. What is left builds and passes its tests; the CI checks it on every change.

**I am not sure my use is allowed.** Open an issue or write to the maintainer before you ship.

## Our commitments

- A version stays under the licence it was published with.
- What is Apache-2.0 stays Apache-2.0: a feature never moves from the open-source part to the enterprise features.
- The name "TideRT" and its logo are trademarks: the code is open, the name is not. A fork must use another name. See [TRADEMARKS.md](TRADEMARKS.md).

## Contributing

Contributions are accepted under the [Contributor License Agreement](CLA.md), with a Developer Certificate of Origin sign-off. See [CONTRIBUTING.md](CONTRIBUTING.md).
