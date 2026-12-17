package ws

import (
	"context"
	"encoding/binary"
	"encoding/json"
	"net/http"
	"strconv"
	"strings"
	"sync"

	"github.com/gorilla/websocket"
	"github.com/tidert/tidert/runtime/internal/application/voice"
	"github.com/tidert/tidert/runtime/internal/platform/safego"
)

const (
	defaultRate  = 8000
	maxFrameSize = 1 << 20
)

func checkOrigin(r *http.Request, allowed []string) bool {
	origin := strings.TrimSpace(r.Header.Get("Origin"))
	if origin == "" {
		return true
	}
	if strings.EqualFold(origin, "null") {
		return false
	}
	if r.Host != "" && (strings.EqualFold(origin, "http://"+r.Host) || strings.EqualFold(origin, "https://"+r.Host)) {
		return true
	}
	for _, a := range allowed {
		if a == "*" || strings.EqualFold(a, origin) {
			return true
		}
	}
	return false
}

func Handler(onCall func(ctx context.Context, c voice.Call)) http.Handler {
	return HandlerWithOrigins(onCall, nil)
}

func HandlerWithOrigins(onCall func(ctx context.Context, c voice.Call), allowedOrigins []string) http.Handler {
	up := websocket.Upgrader{
		ReadBufferSize:  4096,
		WriteBufferSize: 4096,
		CheckOrigin:     func(r *http.Request) bool { return checkOrigin(r, allowedOrigins) },
	}
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		conn, err := up.Upgrade(w, r, nil)
		if err != nil {
			return
		}
		conn.SetReadLimit(maxFrameSize)
		q := r.URL.Query()
		rate := defaultRate
		if v, err := strconv.Atoi(q.Get("rate")); err == nil && v > 0 {
			rate = v
		}
		ctx, cancel := context.WithCancel(r.Context())
		c := &call{
			conn:   conn,
			id:     q.Get("id"),
			caller: q.Get("caller"),
			rate:   rate,
			in:     make(chan voice.Frame, 64),
			out:    make(chan voice.Frame, 256),
			cancel: cancel,
		}
		if c.id == "" {
			c.id = conn.RemoteAddr().String()
		}
		safego.Go("ws.readLoop", func() { c.readLoop(ctx) })
		safego.Go("ws.writeLoop", func() { c.writeLoop(ctx) })
		onCall(ctx, c)
		_ = c.Close()
	})
}

type call struct {
	conn   *websocket.Conn
	id     string
	caller string
	rate   int
	in     chan voice.Frame
	out    chan voice.Frame
	cancel context.CancelFunc

	wmu       sync.Mutex
	closeOnce sync.Once
	inOnce    sync.Once
}

func (c *call) ID() string              { return c.id }
func (c *call) Caller() string          { return c.caller }
func (c *call) In() <-chan voice.Frame  { return c.in }
func (c *call) Out() chan<- voice.Frame { return c.out }

func (c *call) ClearPlayback() {
	c.wmu.Lock()
	defer c.wmu.Unlock()
	_ = c.conn.WriteMessage(websocket.TextMessage, []byte(`{"type":"clear"}`))
}

func (c *call) Notify(msg map[string]any) {
	b, err := json.Marshal(msg)
	if err != nil {
		return
	}
	c.wmu.Lock()
	defer c.wmu.Unlock()
	_ = c.conn.WriteMessage(websocket.TextMessage, b)
}

func (c *call) Hangup() error {
	c.cancel()
	return c.Close()
}

func (c *call) Close() error {
	c.closeOnce.Do(func() {
		c.cancel()
		_ = c.conn.Close()
	})
	return nil
}

func (c *call) readLoop(ctx context.Context) {
	defer c.inOnce.Do(func() { close(c.in) })
	defer c.cancel()
	for {
		mt, data, err := c.conn.ReadMessage()
		if err != nil {
			return
		}
		if mt != websocket.BinaryMessage || len(data) < 2 {
			continue
		}
		select {
		case c.in <- voice.Frame{Samples: decodePCM16(data), Rate: c.rate}:
		case <-ctx.Done():
			return
		}
	}
}

func (c *call) writeLoop(ctx context.Context) {
	for {
		select {
		case <-ctx.Done():
			return
		case f, ok := <-c.out:
			if !ok {
				return
			}
			if err := c.write(encodePCM16(f.Samples)); err != nil {
				c.cancel()
				return
			}
		}
	}
}

func (c *call) write(b []byte) error {
	c.wmu.Lock()
	defer c.wmu.Unlock()
	return c.conn.WriteMessage(websocket.BinaryMessage, b)
}

func decodePCM16(b []byte) []int16 {
	n := len(b) / 2
	s := make([]int16, n)
	for i := range n {
		s[i] = int16(binary.LittleEndian.Uint16(b[2*i:]))
	}
	return s
}

func encodePCM16(s []int16) []byte {
	b := make([]byte, len(s)*2)
	for i, v := range s {
		binary.LittleEndian.PutUint16(b[2*i:], uint16(v))
	}
	return b
}

var (
	_ voice.Call         = (*call)(nil)
	_ voice.LiveNotifier = (*call)(nil)
)
