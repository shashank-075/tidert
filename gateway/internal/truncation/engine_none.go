//go:build !cgo || !(((linux || darwin) && (amd64 || arm64)) || (windows && amd64))

package truncation

// The engine ships no library for this platform: a text is taken at four bytes a token.
func engineCount(string, string) (int, bool) { return 0, false }
