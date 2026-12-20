package mcpserver

import (
	"context"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"mrinspect/internal/reviewer"
)

// newCallReviewer builds the reviewer of one review_mr call the way reviewMR
// does: one forced config and one call logger for the whole call.
func newCallReviewer(deps Deps, projectID, mrIID, mode string) (*reviewer.MRInspectReviewer, error) {
	cfg := forceMCPSettings(deps.Cfg, mode)
	return newCallReviewerWithLogger(deps, cfg, projectID, mrIID, newCallLogger(deps, cfg))
}

// addProbeTool registers an extra tool named name whose handler calls fn,
// through the same panic-catching wrapper the production tools use.
func (s *Server) addProbeTool(name string, fn func(ctx context.Context) (string, error)) {
	type probeIn struct{}
	type probeOut struct{}
	registerTool(s, &mcp.Tool{Name: name, Description: "probe"},
		func(ctx context.Context, _ probeIn) (*mcp.CallToolResult, probeOut, error) {
			text, err := fn(ctx)
			if err != nil {
				return nil, probeOut{}, err
			}
			return &mcp.CallToolResult{Content: []mcp.Content{&mcp.TextContent{Text: text}}}, probeOut{}, nil
		})
}
