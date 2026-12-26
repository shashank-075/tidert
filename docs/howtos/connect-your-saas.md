---
id: connect-your-saas
title: How to connect your SaaS, end to end
---

# How to connect your SaaS, end to end

You have a product with users, data and an API. This guide gives it an
agent that works for each signed-in user: it reads their data, acts in
their name with their rights, and asks before it changes something that
matters. MCP is the only link between your product and the agent's tools.

Everything here runs in one example, a small shop, that our CI starts and
checks on every push:
[Connect your product](https://github.com/tidert/tidert/tree/main/runtime/examples/connect-your-product).
Run it first if you want to see the result before you build yours.

## How it fits together

```
 your page ──────► your backend ──────► runtime ──────► model
                        ▲                  │
                        └──── /mcp ◄───────┘
                     with your user's token
```

| Your product keeps | The runtime does |
|---|---|
| Its users and their sign-in | Trusts that sign-in, creates no account |
| Its data and its rules | Calls your tools with the user's own token |
| Its interface | Serves the conversation and its live events |
| The words of an approval | Waits for the decision, then runs the action once |

You write four things: an MCP endpoint, an `app.yaml`, a token exchange on
your backend, and the chat in your page.

## 1. Choose the tools

A tool is something a user asks for, not a route of your API. Start with
three to ten.

- **Name it `verb_object`**: `list_orders`, `refund_order`.
- **Say what it returns** in its description, and where each id comes from:
  "the id of the order to refund, as `list_orders` gives it". Every id a
  tool takes must come out of another tool.
- **Never take the user's id as a parameter.** Read it from the token. The
  model cannot then ask for someone else's data.
- **Mark what each tool does** with MCP annotations. The runtime reads them:

| Annotation | Effect |
|---|---|
| `readOnlyHint: true` | Low risk, unless the name says `delete_`, `remove_`… Repeated once if the connection drops. |
| `idempotentHint: true` | Repeated once if the connection drops. |
| `destructiveHint: true` | High risk: not offered to the agent unless a rule of your `app.yaml` covers it. |
| none | The name decides: `get_`, `list_`, `search_`… is low, `delete_`, `remove_`… is high, the rest is medium. |

- **Refuse in one plain sentence**, with `isError: true`. The agent reads it
  and can correct itself: "Order 1043 is already refunded."
- **Return what the answer needs.** Past 128 KB, the agent reads only the
  first 6 KB and the last 2 KB, and is told so. Offer a filter or pages.

## 2. Expose them over MCP

Add one endpoint, such as `/mcp`, to the server you already have. There are
official MCP SDKs for the common languages. Two settings matter:

- **Streamable HTTP, stateless.** Each call stands on its own, so any of
  your instances can answer it.
- **Check the bearer token of every request**, as on any route of your API,
  and answer `401` without a valid one.

This is the whole endpoint of the example, in Go:

```go
func mcpHandler() http.Handler {
	tools := mcpsdk.NewStreamableHTTPHandler(func(r *http.Request) *mcpsdk.Server {
		user, _ := userOf(r)
		return shopTools(user)
	}, &mcpsdk.StreamableHTTPOptions{Stateless: true, JSONResponse: true})
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if _, ok := userOf(r); !ok {
			http.Error(w, "sign in first", http.StatusUnauthorized)
			return
		}
		tools.ServeHTTP(w, r)
	})
}
```

`userOf` verifies the token and returns its user. `shopTools` builds the
tools for that user alone.

## 3. Declare the agent

```yaml title="app.yaml"
tools:
  modules:
    mcp:
      config:
        servers:
          shop:
            transport: streamable_http
            url: "https://shop.example.com/mcp"
            timeout: 30
            forward_context: true
            approval_card: true
            auth:
              type: host_token
  capabilities:
    grant:
      - module: mcp
        tools: [list_orders]
      - module: context_builder
        tools: [ask_user]
    approve:
      - module: mcp
        tools: [refund_order]
```

This is the part that concerns your product. The example has the
[whole file](https://github.com/tidert/tidert/blob/main/runtime/examples/connect-your-product/shop-assistant/app.yaml),
with the model and the instructions. The
[MCP page](../language/04d-mcp.md#every-setting-of-a-server) explains every
setting. Check the file with `tided lint app.yaml`.

## 4. Bring your users

1. The runtime trusts the provider that signs your users in: Supabase,
   Auth0, Clerk, Keycloak, Okta or your own server.
2. Your backend exchanges the user's token for a runtime token.
3. Your backend lends the user's token to your MCP server:

```bash
curl -X POST https://agents.example.com/api/apps/shop-assistant/mcp/shop/oauth-token \
  -H "Authorization: Bearer $RUNTIME_TOKEN" -H 'Content-Type: application/json' \
  -d '{"access_token":"'"$USER_TOKEN"'","expires_in":3600}'
```

[Use your existing users](use-your-existing-users.md) gives each step and
the settings of each provider.

The lent token is encrypted at rest and kept for that user, that app and that
server only. Lend it again before it expires: until you do, the tools of
that server are not available to that user.

## 5. Ask before acting

List the tools that change something under `approve`. The turn stops, your
page receives `approval.requested`, and the tool runs only after a yes.

With `approval_card: true`, **your server writes what the user approves**.
Before it asks, the runtime calls your tool with the same arguments and
`_meta.phase` set to `approval_card`. Do every check, change nothing, and
return the text to show:

```go
if req.Params.Meta["phase"] == "approval_card" {
	return text("Refund order 1043\nCanvas tote · €18.90 → back to your card", false), nil, nil
}
```

If you answer with `isError: true`, or with no text, the user is asked
nothing, the action does not run and the agent reads your sentence.

A server that does not know `phase` would run the action during this first
call. Turn `approval_card` on only when every tool you list under `approve`
handles it.

## 6. Tell your tools where the user is

With `forward_context: true`, each call carries this in `_meta`:

| Key | What it holds |
|---|---|
| `client_context` | The `context` your page sent with the message, such as `{"page": "/orders"}` |
| `session_id` | The conversation |
| `call_id` | This call: keep it to recognise a call you have already done |

This is information, not proof. Decide what a user may do from the token.

When the agent answers [a person who writes to your user](connect-a-channel.md#choose-what-the-people-who-write-may-use),
the token is your user's and `_meta.visitor` names that person. It is there whatever the settings: refuse with it what only
your user may do.

### Let a tool end the turn

After each tool, the agent reads the result and goes on. Some tools leave nothing to add: "nothing to report" in a routine,
or a form that your page has just opened. Set `ends_turn: true` on the server, and answer with this `_meta`:

```json
{ "content": [{ "type": "text", "text": "Nothing was sent." }], "_meta": { "ends_turn": true } }
```

The agent is not called again, so it writes nothing more and you do not pay for that call. It goes on all the same if a
tool called at the same time has failed. The API answers `ended_by_tool: true`. On a channel with
`conversation.answers: last`, nothing is sent.

## 7. Put the conversation in your page

A working chat handles
[five events](../api/api-your-interface.md#a-chat-in-five-events).
[Plug in your interface](../api/api-your-interface.md) has each of them,
with a complete client. Your tools can also:

- [ask a question or show their progress](../language/04d-mcp.md#tools-that-ask-report-and-change);
- [show a page of their own](../api/api-your-interface.md#show-the-screen-of-a-tool),
  such as a map or a board;
- [give the user a file](../reference/modules/mcp.md#files-for-the-user).

The same agent can answer on [WhatsApp](whatsapp-agent.md#part-2-the-users-of-your-product)
or [Telegram](connect-telegram.md), with the rights of the person who writes.

## 8. Check it before your users do

- [ ] Two users ask the same question and each gets their own data.
- [ ] A request to `/mcp` without a token gets `401`.
- [ ] A user names another user's id and your tool refuses it.
- [ ] A refused approval changes nothing in your product.
- [ ] A refund approved once happens once.
- [ ] With your MCP server stopped, the agent says so and invents nothing.

The example's
[`e2e.sh`](https://github.com/tidert/tidert/blob/main/runtime/examples/connect-your-product/e2e.sh)
checks the first point without a paid model. Copy it for your product.

## 9. Go to production

- **Serve `/mcp` over https.**
- **A server on a private network** is refused when sign-in is on, so that
  nobody can point the runtime at your internal services. Name the hosts you
  allow in the runtime's environment, separated by commas:
  `TIDE_MCP_PRIVATE_HOSTS=shop.internal`. The runtime's own machine
  (`127.0.0.1`) stays refused.
- **Set `timeout`** to the time your slowest tool needs, from 1 to 300
  seconds. A tool that may take longer should start the work and offer
  another tool that reads its state.
- **Change a tool safely.** The runtime reads your list again within about
  three minutes. Add a parameter as optional first, and remove an old tool once
  no conversation uses it.
- **Watch it.** The [deployment page](../deployment/index.md) shows the
  failed calls and their causes.

## When something does not work

| What you see | Why | What to do |
|---|---|---|
| The agent has no tool of your server | No valid token was lent for this user, or the server did not answer | Lend the token again, then look for `mcp` in the runtime's log |
| "no valid token of this user" | The lent token has expired | Lend a new one before `expires_in` ends |
| `invalid_grant` at the exchange | `iss`, `aud` or the key does not match | Compare them with one of your real tokens, character for character |
| One tool is missing | Its risk is above `max_risk_level` | Name it under `grant` or `approve` |
| A rule has no effect, with `TRT-W0016` | It uses the full name | Write `refund_order`, not `mcp_shop__refund_order` |
| The connection is refused on a private address | The host is not named | Add it to `TIDE_MCP_PRIVATE_HOSTS` |

## Related

- [MCP: every setting](../language/04d-mcp.md)
- [Use your existing users](use-your-existing-users.md)
- [Plug in your interface](../api/api-your-interface.md)
