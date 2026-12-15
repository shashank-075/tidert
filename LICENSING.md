# Licensing

TideRT is free to use, embed and modify in your own products. One thing is reserved: offering it, or something built from it, as a product that competes with TideRT.

## What each part is under

| Part | Directory | Licence |
|---|---|---|
| Runtime (daemon, engines, built-in modules) | `runtime/` (except the two folders below) | [PolyForm Shield 1.0.0](LICENSE) |
| Agent harness | `harness/` | [PolyForm Shield 1.0.0](LICENSE) |
| Gateway | `gateway/` | [PolyForm Shield 1.0.0](gateway/LICENSE) |
| Module and middleware SDK | `runtime/pkg/` | [Apache-2.0](runtime/pkg/LICENSE) |
| CLI and clients | `clients/` | [Apache-2.0](clients/LICENSE) |
| Dashboard | `dashboard/` | [PolyForm Shield 1.0.0](dashboard/LICENSE) |
| Examples | `runtime/examples/` | [Apache-2.0](runtime/examples/LICENSE) |
| Enterprise features | any `ee/` directory, any file named `*.ee.*` | [TideRT Enterprise License](LICENSE_EE.md) |

A file is under the licence of the nearest `LICENSE` file above it, except enterprise files, which are always under the TideRT Enterprise License. Third-party components bundled with TideRT keep their own licences: see [NOTICE](NOTICE).

The [PolyForm Shield License](https://polyformproject.org/licenses/shield/1.0.0) is a standard licence. It allows every use, production and commercial use included, except providing a product that competes with TideRT, even free of charge.

**Earlier versions.** v0.2.0 and earlier were published with the runtime, the harness and the gateway under FSL-1.1-ALv2 and the dashboard under Apache-2.0. A copy of those versions is under the licence it came with; every later version is under the licences above.

## Questions people ask

**Can my company run TideRT in production, for free?** Yes. Internal use, production use and commercial use are allowed.

**Can I embed it in a product I sell?** Yes, if your product is not itself an agent runtime or platform. A booking tool, a CRM, a support desk or an analytics product that uses TideRT to run its own agents is fine.

**Can I modify it and keep my changes private?** Yes. You do not have to publish your changes.

**Can I offer it to my own customers as part of my SaaS?** Yes, as long as what your customers buy is your product, not hosted agent runtime capacity.

**What is not allowed?** Offering others a product or service that competes with TideRT: hosted TideRT, an "agents as a service" platform built on it, a managed agent runtime, or a model gateway or agent dashboard built from ours. The exact text is "Noncompete" and "Competition" in [LICENSE](LICENSE).

**Can I write and sell my own modules, connectors or tools?** Yes. The SDK in `runtime/pkg/` and the clients are Apache-2.0, with no restriction.

**What are the enterprise features?** Features for large deployments, in `ee/` directories, under the [TideRT Enterprise License](LICENSE_EE.md): you may read them and try them in development, and need a subscription to use them in production.

**I am not sure my use is allowed.** Open an issue or write to the maintainer before you ship; the answer is usually yes.

## Our commitments

- A version stays under the licence it was published with.
- The SDK, the clients and the examples stay Apache-2.0.
- The name "TideRT" and its logo are trademarks: the code is open, the name is not. A fork must use another name. See [TRADEMARKS.md](TRADEMARKS.md).

## Contributing

Contributions are accepted under the [Contributor License Agreement](CLA.md), with a Developer Certificate of Origin sign-off. See [CONTRIBUTING.md](CONTRIBUTING.md).
