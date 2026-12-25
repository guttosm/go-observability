package middleware

import (
	"strings"

	"github.com/gin-gonic/gin"
)

// MaskDigits returns a path sanitizer for WithPathSanitizer that hides the numbers of a path:
// every run of at least minRun ASCII digits is replaced by the same number of "*".
//
//	MaskDigits(6): /customers/52998224725/orders/12 -> /customers/***********/orders/12
//
// The length of a run is kept on purpose: it tells a document of eleven digits from one of
// ten, which is often why the request failed, and it says nothing about whose document it was.
//
// Parameters:
//   - minRun: the shortest run that is masked. Pick it above the numbers the routes themselves
//     hold ("/v2", "/oauth2"), and no higher than the shortest identifier to hide. A value
//     below 1 is 1: every digit is masked.
//
// Returns:
//   - func(*gin.Context, string) string: the sanitizer. It does not use the context, and it
//     returns the path itself, without allocating, when no run is long enough.
//
// Behavior:
//   - A run ends at the first byte that is not a digit, so an identifier written with
//     punctuation is several short runs: 529.982.247-25 is runs of three, three, three and two
//     digits, and MaskDigits(3) leaves the last two. Use MaskDigits(1) where clients may send
//     formatted identifiers.
//   - Only the ASCII digits 0 to 9 are digits. The path is already decoded, so a digit sent as
//     "%35" is masked as well.
func MaskDigits(minRun int) func(*gin.Context, string) string {
	minRun = max(minRun, 1)

	return func(_ *gin.Context, path string) string {
		return maskDigits(path, minRun)
	}
}

// maskDigits returns path with every run of at least minRun digits written as "*", one per
// digit. It reads path once and copies it only from the first run it masks.
func maskDigits(path string, minRun int) string {
	var masked strings.Builder

	// copied is how much of path is already in masked: zero until the first run is masked.
	copied := 0

	for start := 0; start < len(path); {
		if !isDigit(path[start]) {
			start++
			continue
		}

		end := start + 1
		for end < len(path) && isDigit(path[end]) {
			end++
		}

		if end-start >= minRun {
			if copied == 0 {
				masked.Grow(len(path))
			}

			masked.WriteString(path[copied:start])

			for range end - start {
				masked.WriteByte('*')
			}

			copied = end
		}

		start = end
	}

	if copied == 0 {
		return path
	}

	masked.WriteString(path[copied:])

	return masked.String()
}

// isDigit reports whether b is an ASCII digit.
func isDigit(b byte) bool {
	return b >= '0' && b <= '9'
}
