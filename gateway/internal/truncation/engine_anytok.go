//go:build cgo && (linux || darwin) && (amd64 || arm64)

package truncation

import "github.com/mbathe/anytok/sdks/go"

func engineCount(text, model string) (int, bool) {
	n, err := anytok.CountRaw(text, model)
	return n, err == nil
}
