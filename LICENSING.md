# Licensing

TideRT is free to use, embed and modify in your own products, deployed on your own infrastructure. One thing is reserved: offering TideRT itself to others as a hosted or managed service.

## What each part is under

| Part | Directory | Licence |
|---|---|---|
| Runtime (daemon, engines, built-in modules) | `runtime/` (except the two folders below) | [Elastic License 2.0](LICENSE) |
| Agent harness | `harness/` | [Elastic License 2.0](LICENSE) |
| Gateway | `gateway/` | [Elastic License 2.0](gateway/LICENSE) |
| Dashboard | `dashboard/` | [Elastic License 2.0](dashboard/LICENSE) |
| Module and middleware SDK | `runtime/pkg/` | [Apache-2.0](runtime/pkg/LICENSE) |
| CLI and clients | `clients/` | [Apache-2.0](clients/LICENSE) |
| Examples | `runtime/examples/` | [Apache-2.0](runtime/examples/LICENSE) |
| Enterprise features | any `ee/` directory, any file named `*.ee.*` | [TideRT Enterprise License](LICENSE_EE.md) |

A file is under the licence of the nearest `LICENSE` file above it, except enterprise files, which are always under the TideRT Enterprise License. Third-party components bundled with TideRT keep their own licences: see [NOTICE](NOTICE).

The Elastic License 2.0 (ELv2) is the licence of Elasticsearch, Kibana and other products that are also offered as a hosted service. It has no expiry: it does not turn into another licence after some years.

## Questions people ask

**Can my company run TideRT in production, for free?** Yes. Internal use, production use and commercial use are allowed.

**Can I embed it in a product I sell?** Yes. A booking tool, a CRM, a support desk or an analytics product that uses TideRT to run its own agents is fine, whether you sell it as software or as your own SaaS.

**Can I modify it and keep my changes private?** Yes. You do not have to publish your changes.

**What is not allowed?** Three things, in the licence's own words ([LICENSE](LICENSE), "Limitations"):
- providing the software to third parties as a hosted or managed service, where the service gives users access to any substantial set of its features or functionality: for example selling hosted TideRT, an "agents as a service" platform that is TideRT under another name, or a managed TideRT gateway;
- moving, changing, disabling or circumventing licence key functionality, or removing or hiding what a licence key protects;
- altering, removing or obscuring licensing, copyright or other notices.

**Can I fork it?** Yes, for your own use and your own products, under the same licence. A fork may not be offered as a hosted or managed service, and may not use the TideRT name (see [TRADEMARKS.md](TRADEMARKS.md)).

**Can I write and sell my own modules, connectors or tools?** Yes. The SDK in `runtime/pkg/`, the clients and the examples are Apache-2.0, with no restriction.

**What are the enterprise features?** Features for large deployments, in `ee/` directories, under the [TideRT Enterprise License](LICENSE_EE.md): you may read them and try them in development, and need a subscription to use them in production.

**What about the versions released before this licence?** TideRT 0.1.0 and 0.1.1 were released under the Functional Source License (FSL-1.1-ALv2). Those two releases stay under it. Every later release is under the licences above.

**I am not sure my use is allowed.** Open an issue or write to the maintainer before you ship; the answer is usually yes.

## Our commitments

- The licence of a released version never changes.
- The SDK, the clients and the examples stay Apache-2.0.
- The name "TideRT" and its logo are trademarks: the code can be forked, the name cannot. See [TRADEMARKS.md](TRADEMARKS.md).

## Contributing

Contributions are accepted under the licence of the directory they change, with a Developer Certificate of Origin sign-off. See [CONTRIBUTING.md](CONTRIBUTING.md).
