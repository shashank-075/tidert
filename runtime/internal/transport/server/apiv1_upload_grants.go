package server

import (
	"sync"
	"time"
)

const (
	v1UploadGrantTTL = 24 * time.Hour
	v1UploadGrantMax = 200_000
)

type v1UploadGrants struct {
	mu   sync.Mutex
	byID map[string]time.Time
}

func (g *v1UploadGrants) key(owner, hash string) string { return owner + "\x00" + hash }

func (g *v1UploadGrants) grant(hash string, owners ...string) {
	now := time.Now()
	g.mu.Lock()
	defer g.mu.Unlock()
	if g.byID == nil {
		g.byID = map[string]time.Time{}
	}
	if len(g.byID) >= v1UploadGrantMax {
		for k, at := range g.byID {
			if now.Sub(at) > v1UploadGrantTTL {
				delete(g.byID, k)
			}
		}
		if len(g.byID) >= v1UploadGrantMax {
			for k := range g.byID {
				delete(g.byID, k)
				if len(g.byID) < v1UploadGrantMax*9/10 {
					break
				}
			}
		}
	}
	for _, o := range owners {
		if o != "" {
			g.byID[g.key(o, hash)] = now
		}
	}
}

func (g *v1UploadGrants) allowed(hash string, owners ...string) bool {
	now := time.Now()
	g.mu.Lock()
	defer g.mu.Unlock()
	for _, o := range owners {
		if o == "" {
			continue
		}
		if at, ok := g.byID[g.key(o, hash)]; ok && now.Sub(at) <= v1UploadGrantTTL {
			return true
		}
	}
	return false
}

// v1UploadOwners names the grants a principal records when it uploads and
// checks when it uses a file: the caller, and for a project's own server key
// the project, whose server acts for all its users. A token held by an end user
// neither grants nor uses its project's uploads.
func v1UploadOwners(p *v1Principal) []string {
	if p == nil {
		return []string{"anonymous"}
	}
	var out []string
	if c := v1Caller(p); c != "" {
		out = append(out, "caller:"+c)
	}
	if p.Kind == v1Project && p.Project != nil {
		if !p.ClientToken {
			out = append(out, "project:"+p.Project.ID)
		}
	}
	if len(out) == 0 {
		out = append(out, "anonymous")
	}
	return out
}
