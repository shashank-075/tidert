package mcp

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"testing"

	mcpsdk "github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/tidert/tidert/runtime/pkg/module"
)

func TestTools_EveryPageOfTheListIsRead(t *testing.T) {
	srv := mcpsdk.NewServer(&mcpsdk.Implementation{Name: "large", Version: "1"}, &mcpsdk.ServerOptions{PageSize: 2})
	for i := range 5 {
		mcpsdk.AddTool(srv, &mcpsdk.Tool{Name: fmt.Sprintf("tool_%d", i), Description: "one of five"},
			func(context.Context, *mcpsdk.CallToolRequest, struct{}) (*mcpsdk.CallToolResult, any, error) {
				return &mcpsdk.CallToolResult{}, nil, nil
			})
	}
	h := mcpsdk.NewStreamableHTTPHandler(func(*http.Request) *mcpsdk.Server { return srv }, &mcpsdk.StreamableHTTPOptions{Stateless: true, JSONResponse: true})
	ts := httptest.NewServer(h)
	t.Cleanup(ts.Close)

	ctx := module.WithModuleConfig(context.Background(), map[string]any{
		"servers": map[string]any{"srv": map[string]any{"transport": "streamable_http", "url": ts.URL}},
	})
	m := New()
	t.Cleanup(func() { m.pool.shutdown(context.Background()) })
	var names []string
	for _, spec := range m.LiveTools(ctx) {
		names = append(names, spec.Name)
	}
	for i := range 5 {
		if want := fmt.Sprintf("mcp_srv__tool_%d", i); !slices.Contains(names, want) {
			t.Errorf("%s is missing: the agent only has %v", want, names)
		}
	}
}

func TestAllPages(t *testing.T) {
	lost := errors.New("connection lost")
	type page struct {
		items []int
		next  string
		err   error
	}
	for name, c := range map[string]struct {
		pages map[string]page
		want  []int
		err   error
	}{
		"one page":                {map[string]page{"": {[]int{1, 2}, "", nil}}, []int{1, 2}, nil},
		"three pages":             {map[string]page{"": {[]int{1}, "a", nil}, "a": {[]int{2}, "b", nil}, "b": {[]int{3}, "", nil}}, []int{1, 2, 3}, nil},
		"a cursor given again":    {map[string]page{"": {[]int{1}, "a", nil}, "a": {[]int{2}, "a", nil}}, []int{1, 2}, nil},
		"the second page is lost": {map[string]page{"": {[]int{1}, "a", nil}, "a": {nil, "", lost}}, []int{1}, lost},
		"the first page is lost":  {map[string]page{"": {nil, "", lost}}, nil, lost},
	} {
		t.Run(name, func(t *testing.T) {
			got, err := allPages(func(cursor string) ([]int, string, error) {
				p := c.pages[cursor]
				return p.items, p.next, p.err
			})
			if !slices.Equal(got, c.want) || !errors.Is(err, c.err) {
				t.Fatalf("got %v, %v; want %v, %v", got, err, c.want, c.err)
			}
		})
	}
}
