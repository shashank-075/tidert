package mcp

import (
	"context"
	"sync"

	mcpsdk "github.com/modelcontextprotocol/go-sdk/mcp"
)

type sharedConn struct {
	mcpConn
	mu       sync.Mutex
	inflight int
	retiring bool
	closed   bool
}

func share(c mcpConn) mcpConn {
	if c == nil {
		return nil
	}
	if s, ok := c.(*sharedConn); ok {
		return s
	}
	return &sharedConn{mcpConn: c}
}

func (s *sharedConn) hold() {
	s.mu.Lock()
	s.inflight++
	s.mu.Unlock()
}

func (s *sharedConn) done() {
	s.mu.Lock()
	s.inflight--
	shut := s.retiring && s.inflight == 0 && !s.closed
	if shut {
		s.closed = true
	}
	s.mu.Unlock()
	if shut {
		_ = s.mcpConn.close()
	}
}

func (s *sharedConn) callTool(ctx context.Context, name string, args any) (*mcpsdk.CallToolResult, error) {
	s.hold()
	defer s.done()
	return s.mcpConn.callTool(ctx, name, args)
}

func (s *sharedConn) getPrompt(ctx context.Context, name string, args map[string]string) (*mcpsdk.GetPromptResult, error) {
	s.hold()
	defer s.done()
	return s.mcpConn.getPrompt(ctx, name, args)
}

func (s *sharedConn) readResource(ctx context.Context, uri string) (*mcpsdk.ReadResourceResult, error) {
	s.hold()
	defer s.done()
	return s.mcpConn.readResource(ctx, uri)
}

func (s *sharedConn) busy() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.inflight > 0
}

func (s *sharedConn) close() error {
	s.mu.Lock()
	s.retiring = true
	shut := s.inflight == 0 && !s.closed
	if shut {
		s.closed = true
	}
	s.mu.Unlock()
	if shut {
		return s.mcpConn.close()
	}
	return nil
}
