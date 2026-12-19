//go:build !treesitter

package filesystem

import "time"

func astChunks(path string, src []byte) []sChunk { return nil }

func codeContextFor(root string, maxBytes int64, path string, line int) symContext {
	return symContext{}
}

func purgeIdleCGraphs(_ time.Time) {}
