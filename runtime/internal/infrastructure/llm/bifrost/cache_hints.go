package bifrost

import (
	"strings"

	"github.com/tidert/tidert/runtime/internal/infrastructure/llm"
)

const recapSentinel = "\n<recap>\n"

func isVolatileRecap(m *llm.ChatMessage) bool {
	return m.Role == "system" && strings.Contains(m.Content, recapSentinel)
}

// selfCachingModels name the model families whose providers cache the longest prefix they have already read, with no
// marker. A marker does harm there: the marked message is sent as content blocks and the others as a plain string, so a
// marker that moves as the conversation grows rewrites the message it leaves, and the cache stops at that message.
var selfCachingModels = []string{"deepseek"}

func cachesPrefixesByItself(model string) bool {
	model = strings.ToLower(model)
	for _, family := range selfCachingModels {
		if strings.Contains(model, family) {
			return true
		}
	}
	return false
}

var ephemeralCC = &llm.CacheControl{Type: "ephemeral"}

const (
	recentTurnsKeptUncached = 2
	deepAnchorThreshold     = 10
)

func markStablePrefixCacheable(req *llm.ChatRequest, tail int) int {
	if req == nil || len(req.Messages) == 0 {
		return 0
	}

	used := 0

	firstSysIdx, lastSysIdx := -1, -1
	for i := range req.Messages {
		if req.Messages[i].Role != "system" {
			break
		}
		if isVolatileRecap(&req.Messages[i]) {
			continue
		}
		if firstSysIdx < 0 {
			firstSysIdx = i
		}
		lastSysIdx = i
	}
	if firstSysIdx >= 0 {
		markMessageCacheable(&req.Messages[firstSysIdx])
		used++
	}
	if lastSysIdx > firstSysIdx {
		markMessageCacheable(&req.Messages[lastSysIdx])
		used++
	}

	if n := len(req.Tools); n > 0 {
		req.Tools[n-1].CacheControl = ephemeralCC
		used++
	}

	if tail < 0 {
		tail = recentTurnsKeptUncached
	}
	if used < 4 && len(req.Messages) > tail+1 {
		anchor := len(req.Messages) - 1 - tail
		if anchor > lastSysIdx {
			markMessageCacheable(&req.Messages[anchor])
			used++
		}
	}

	if used < 4 && len(req.Messages) > deepAnchorThreshold {
		anchor3 := len(req.Messages) - 1 - tail
		midStart := lastSysIdx + 1
		if midStart < 0 {
			midStart = 0
		}
		mid := midStart + (anchor3-midStart)/2
		if mid > lastSysIdx && mid < anchor3 {
			markMessageCacheable(&req.Messages[mid])
			used++
		}
	}

	return used
}

func clearCacheMarks(req *llm.ChatRequest) {
	for i := range req.Messages {
		req.Messages[i].CacheControl = nil
		for j := range req.Messages[i].Parts {
			req.Messages[i].Parts[j].CacheControl = nil
		}
	}
	for i := range req.Tools {
		req.Tools[i].CacheControl = nil
	}
}

func markMessageCacheable(m *llm.ChatMessage) {
	if m == nil || isVolatileRecap(m) {
		return
	}
	if n := len(m.Parts); n > 0 {
		m.Parts[n-1].CacheControl = ephemeralCC
		return
	}
	m.CacheControl = ephemeralCC
}

func needsContentBlocks(m *llm.ChatMessage) bool {
	if m == nil {
		return false
	}
	if m.CacheControl != nil {
		return true
	}
	for i := range m.Parts {
		if m.Parts[i].CacheControl != nil {
			return true
		}
	}
	return len(m.Parts) > 0
}
