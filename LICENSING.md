# Licensing

TideRT is free to use, embed and modify in your own products. One thing is reserved: offering it, or something built from it, as a competing agent runtime or hosted service.

## What each part is under

| Part | Directory | Licence |
|---|---|---|
| Runtime (daemon, engines, built-in modules) | `runtime/` (except the two folders below) | [FSL-1.1-ALv2](LICENSE) |
| Agent harness | `harness/` | [FSL-1.1-ALv2](LICENSE) |
| Gateway | `gateway/` | [FSL-1.1-ALv2](gateway/LICENSE) |
| Module and middleware SDK | `runtime/pkg/` | [Apache-2.0](runtime/pkg/LICENSE) |
| CLI and clients | `clients/` | [Apache-2.0](clients/LICENSE) |
| Dashboard | `dashboard/` | [Apache-2.0](dashboard/LICENSE) |
| Examples | `runtime/examples/` | [Apache-2.0](runtime/examples/LICENSE) |
| Enterprise features | any `ee/` directory, any file named `*.ee.*` | [TideRT Enterprise License](LICENSE_EE.md) |

A file is under the licence of the nearest `LICENSE` file above it, except enterprise files, which are always under the TideRT Enterprise License. Third-party components bundled with TideRT keep their own licences: see [NOTICE](NOTICE).

The Functional Source License (FSL) is the licence Sentry wrote, used by several companies whose product is also a hosted service. Each version of the FSL-licensed parts **becomes Apache-2.0 two years after it is released**, automatically and irrevocably.

## Questions people ask

**Can my company run TideRT in production, for free?** Yes. Internal use, production use and commercial use are allowed.

**Can I embed it in a product I sell?** Yes, if your product is not itself an agent runtime or platform. A booking tool, a CRM, a support desk or an analytics product that uses TideRT to run its own agents is fine.

**Can I modify it and keep my changes private?** Yes. You do not have to publish your changes.

**Can I offer it to my own customers as part of my SaaS?** Yes, as long as what your customers buy is your product, not hosted agent runtime capacity.

**What is not allowed?** Making TideRT available to others in a commercial product or service that substitutes for TideRT, for TideRT Cloud, or offers the same or substantially similar functionality. For example: selling hosted TideRT, an "agents as a service" platform built on it, or a managed agent runtime. The exact text is the "Competing Use" definition in [LICENSE](LICENSE).

**Can I write and sell my own modules, connectors or tools?** Yes. The SDK in `runtime/pkg/` and the clients are Apache-2.0, with no restriction.

**What about versions older than two years?** They are Apache-2.0: you may use them for anything, competing use included. Enterprise features are not part of this: they stay under the TideRT Enterprise License.

**What are the enterprise features?** Features for large deployments, in `ee/` directories, under the [TideRT Enterprise License](LICENSE_EE.md): you may read them and try them in development, and need a subscription to use them in production.

**I am not sure my use is allowed.** Open an issue or write to the maintainer before you ship; the answer is usually yes.

## Our commitments

- The licence of a released version never changes, except the move to Apache-2.0 the FSL itself makes two years later.
- The parts that are Apache-2.0 today stay Apache-2.0.
- The name "TideRT" and its logo are trademarks: the code is open, the name is not. A fork must use another name. See [TRADEMARKS.md](TRADEMARKS.md).

## Contributing

Contributions are accepted under the licence of the directory they change, with a Developer Certificate of Origin sign-off. See [CONTRIBUTING.md](CONTRIBUTING.md).
