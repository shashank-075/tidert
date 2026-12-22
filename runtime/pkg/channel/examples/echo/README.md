# echo: an example channel

```
go build -o echo .
```

Copy this directory to `~/.tide/channels/echo/1.0.0/` to install it.

- A message comes in as `POST {"id": "...", "from": "...", "text": "..."}` with the header `X-Echo-Secret`.
- An answer goes out as `POST <api_base>/messages` with `{"to": "...", "text": "..."}`.

`conformance.yaml` holds the cases the conformance suite runs against it
(`pkg/channel/channeltest`): copy it next to your own plugin and replace the requests with your platform's.
