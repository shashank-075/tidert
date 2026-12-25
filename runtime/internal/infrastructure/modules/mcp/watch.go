package mcp

import (
	"context"

	"github.com/tidert/tidert/runtime/internal/platform/safego"
)

// owner is whose tools a connection lists.
type owner struct{ app, user string }

// toolsChanged lists a server's tools again. A server that announces ten changes in a row is listed once or twice.
func (p *pool) toolsChanged(id string) {
	p.relistMu.Lock()
	_, running := p.relisting[id]
	p.relisting[id] = running
	p.relistMu.Unlock()
	if running {
		return
	}
	safego.Go("mcp.relist", func() {
		for {
			p.relist(id)
			p.relistMu.Lock()
			again := p.relisting[id]
			if again {
				p.relisting[id] = false
			} else {
				delete(p.relisting, id)
			}
			p.relistMu.Unlock()
			if !again {
				return
			}
		}
	})
}

// relist reads a server's tools and says whose list changed.
func (p *pool) relist(id string) bool {
	ent := p.getEntry(id)
	if ent == nil || ent.conn == nil {
		return false
	}
	ctx, cancel := context.WithTimeout(context.Background(), capTimeout)
	defer cancel()
	tools, err := ent.conn.listTools(ctx)
	if err != nil {
		return false
	}
	print := toolsFingerprint(tools)
	p.mu.Lock()
	changed := print != ent.print
	if changed {
		ent.tools, ent.print = tools, print
	}
	ent.toolsAt = p.now()
	onChange, whose := p.onChange, ent.spec.owner
	p.mu.Unlock()
	if changed && onChange != nil {
		onChange(whose)
	}
	return changed
}
