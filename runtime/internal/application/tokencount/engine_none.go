//go:build !cgo || !(((linux || darwin) && (amd64 || arm64)) || (windows && amd64))

package tokencount

// The engine ships no library for this platform. Nothing is exact here: the provider's counts are the measure, and a text
// it has not counted is taken at four bytes a token.
func engineCount(string, string) (int, bool) { return 0, false }

func withoutEngine(text string) int { return (len(text) + 3) / 4 }
