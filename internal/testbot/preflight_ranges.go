package testbot

import "github.com/olaola-chat/ps-devtools-mcp/internal/preflightranges"

// PreflightRange is an inclusive range of reserved two-digit mobile suffixes.
type PreflightRange = preflightranges.Range

// ParsePreflightRanges decodes and validates the startup scope.
func ParsePreflightRanges(raw string) ([]PreflightRange, error) {
	return preflightranges.Parse(raw)
}

func validatePreflightRanges(ranges []PreflightRange) error {
	return preflightranges.Validate(ranges)
}
