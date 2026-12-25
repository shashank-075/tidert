# Connect your product

A small shop plugs in an assistant the way a real product does, with nothing
built around the runtime:

| The shop | The runtime |
| --- | --- |
| Signs its customers' tokens and publishes its keys, like any identity provider | Trusts those tokens for the shop's agent only (`auth.issuers`) and exchanges them for runtime tokens |
| Exposes `list_orders` and `refund_order` over MCP | Calls them with the customer's own token: the agent can only act for that customer |
| Writes the card the customer approves before a refund | Shows it, waits for the decision, then runs the refund once |
| Keeps its own chat page | Serves the conversation and its live events (`/v1/conversations`, `/events`) |

```
runtime/examples/connect-your-product/
├── runtime.yaml            the runtime's config (secrets come from the environment)
├── shop-assistant/app.yaml the agent: model, instructions, the shop's tools, what needs approval
└── shop/                   the product: users, tools over MCP, its page and server
```

## Run it

From the `runtime/` folder of the repository, with Go and a model key for any
OpenAI-compatible API (OpenAI, OpenRouter, Ollama…). Every command below runs
from there. First, once:

```bash
cd runtime
make build
```

Then, in each of the two terminals, from `runtime/`:

```bash
# The secret the shop's server uses to exchange its customers' tokens. The shop
# and the runtime must share it: it is drawn once, kept in .data, and each
# terminal reads the same one.
mkdir -p examples/connect-your-product/.data
[ -f examples/connect-your-product/.data/shop-secret ] || openssl rand -hex 32 > examples/connect-your-product/.data/shop-secret
export SHOP_CLIENT_SECRET=$(cat examples/connect-your-product/.data/shop-secret)
export SHOP_CLIENT_SECRET_SHA256=$(printf %s "$SHOP_CLIENT_SECRET" | sha256sum | cut -d' ' -f1)

# The shop runs on this machine. With auth on, the runtime refuses MCP servers
# on local or private addresses (an SSRF guard); turn it off for this example
# only. On a server, keep it on and name a private host in
# TIDE_MCP_PRIVATE_HOSTS instead.
export TIDE_EGRESS_GUARD=0

# The model the agent runs on.
export MODEL_BASE_URL=https://api.openai.com/v1 MODEL=gpt-4.1-mini MODEL_API_KEY=sk-...
```

Terminal 1, the shop (start it first: the runtime reads its keys):

```bash
go run ./examples/connect-your-product/shop
```

Terminal 2, the runtime:

```bash
./bin/tided -config examples/connect-your-product/runtime.yaml run
```

Open <http://127.0.0.1:3000>, sign in as Alice, and try:

- « What did I order? »: the agent reads Alice's orders, and only hers.
- « Refund my tote »: a card written by the shop asks Alice to approve
  « Refund order 1043 · Canvas tote · €18.90 → back to your card ». Approve, and
  the order shows as refunded. Reject with a reason, and the agent answers with it.
- « Refund an order »: the agent asks which one, with Alice's orders as choices.
- Reload the page: the conversation comes back as it was.

Sign in as Bob: he sees his own orders, and the agent cannot touch Alice's.

## Where to look

- `shop/main.go`, `runtimeFor`: the token exchange, and the customer's token
  lent to the runtime for the shop's tools.
- `shop/main.go`, `refund_order`: the card the customer approves
  (`_meta.phase = "approval_card"`), then the refund.
- `shop/index.html`, `show`: each event of the runtime and how the page shows it.
  The guide: [Plug in your interface](../../../docs/api/api-your-interface.md).
- `runtime.yaml`: an identity provider on this machine may serve its keys over
  plain http; anywhere else they must be served over https.
