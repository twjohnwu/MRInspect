package mcpserver

import "mrinspect/internal/reviewer"

// decodeFindingsBlock reads the findings block of a review note body (REQ-05).
// reason is empty on success. T10 stub: it reports no block for every body.
func decodeFindingsBlock(string) (reviewer.BlockPayload, string) {
	return reviewer.BlockPayload{}, "no_block"
}
