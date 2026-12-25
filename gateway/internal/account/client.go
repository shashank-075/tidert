package account

import (
	"sync"
	"sync/atomic"

	bifrost "github.com/maximhq/bifrost/core"
	"github.com/maximhq/bifrost/core/schemas"
	"github.com/rs/zerolog/log"
)

// startCalls is how many calls a provider can take at once before it grows.
// The library reserves a worker, about 10 KB, for each one.
const startCalls = 500

// growth multiplies the room of a provider when half of it is in use.
const growth = 4

// Client calls the providers and gives each one more room as its calls grow, so
// that an idle gateway stays small and a busy one never makes a call wait.
type Client struct {
	*bifrost.Bifrost
	account   *DynamicAccount
	providers sync.Map // schemas.ModelProvider -> *room
}

type room struct {
	inFlight atomic.Int64
	size     atomic.Int64
	growing  atomic.Bool
}

func NewClient(b *bifrost.Bifrost, a *DynamicAccount) *Client {
	return &Client{Bifrost: b, account: a}
}

func (c *Client) enter(p schemas.ModelProvider) *room {
	v, ok := c.providers.Load(p)
	if !ok {
		r := &room{}
		r.size.Store(int64(c.account.callsAtOnce(p)))
		v, _ = c.providers.LoadOrStore(p, r)
	}
	r := v.(*room)
	if n := r.inFlight.Add(1); n > r.size.Load()/2 && r.size.Load() < int64(maxCalls()) && r.growing.CompareAndSwap(false, true) {
		go c.grow(p, r)
	}
	return r
}

func (r *room) leave() { r.inFlight.Add(-1) }

// grow moves the provider to a larger set of workers. The calls in progress end
// on the previous one.
func (c *Client) grow(p schemas.ModelProvider, r *room) {
	defer r.growing.Store(false)
	for {
		size, limit := r.size.Load(), int64(maxCalls())
		if size >= limit || r.inFlight.Load() <= size/2 {
			return
		}
		next := min(max(size, r.inFlight.Load())*growth, limit)
		c.account.setCallsAtOnce(p, int(next))
		if err := c.UpdateProvider(p); err != nil {
			c.account.setCallsAtOnce(p, int(size))
			log.Error().Err(err).Str("provider", string(p)).Int64("calls_at_once", size).Msg("the provider could not be given more room")
			return
		}
		r.size.Store(next)
		log.Info().Str("provider", string(p)).Int64("calls_at_once", next).Msg("provider given more room")
	}
}

func (c *Client) ChatCompletionRequest(ctx *schemas.BifrostContext, req *schemas.BifrostChatRequest) (*schemas.BifrostChatResponse, *schemas.BifrostError) {
	defer c.enter(req.Provider).leave()
	return c.Bifrost.ChatCompletionRequest(ctx, req)
}

func (c *Client) ChatCompletionStreamRequest(ctx *schemas.BifrostContext, req *schemas.BifrostChatRequest) (chan *schemas.BifrostStreamChunk, *schemas.BifrostError) {
	defer c.enter(req.Provider).leave()
	return c.Bifrost.ChatCompletionStreamRequest(ctx, req)
}

func (c *Client) ResponsesRequest(ctx *schemas.BifrostContext, req *schemas.BifrostResponsesRequest) (*schemas.BifrostResponsesResponse, *schemas.BifrostError) {
	defer c.enter(req.Provider).leave()
	return c.Bifrost.ResponsesRequest(ctx, req)
}

func (c *Client) ResponsesStreamRequest(ctx *schemas.BifrostContext, req *schemas.BifrostResponsesRequest) (chan *schemas.BifrostStreamChunk, *schemas.BifrostError) {
	defer c.enter(req.Provider).leave()
	return c.Bifrost.ResponsesStreamRequest(ctx, req)
}

func (c *Client) EmbeddingRequest(ctx *schemas.BifrostContext, req *schemas.BifrostEmbeddingRequest) (*schemas.BifrostEmbeddingResponse, *schemas.BifrostError) {
	defer c.enter(req.Provider).leave()
	return c.Bifrost.EmbeddingRequest(ctx, req)
}
