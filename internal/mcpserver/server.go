package mcpserver

import (
	"context"
	"io"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"mrinspect/internal/ai"
	"mrinspect/internal/config"
	"mrinspect/internal/interfaces"
	"mrinspect/internal/logger"
	"mrinspect/internal/reviewer"
)

// Deps carries everything the MCP server needs from the process that starts it.
type Deps struct {
	Cfg           config.Config                                                // passed through as-is; forceMCPSettings applies per call
	MCP           Config                                                       // startup settings of the mcp subcommand
	GitLabFor     func(config.Config, *logger.Logger) interfaces.IGitLabClient // per-call GitLab client
	ProviderFor   func(config.Config, *logger.Logger) (ai.Provider, error)     // per-call AI provider
	RAGPath       reviewer.RAGReviewPath                                       // nil when there is no startup project
	MultiLane     *reviewer.MultiLaneReviewPath                                // nil when there is no startup project
	LogWriter     io.Writer                                                    // os.Stderr in production
	ReviewTimeout time.Duration                                                // 600s in production
	NoteByteLimit int64                                                        // 64 MiB in production
}

// Server is the MCP server exposing the three read-only review tools.
type Server struct {
	deps Deps
	srv  *mcp.Server
}

// New builds the server. STUB (T4 RED): no tools are registered yet.
func New(deps Deps) (*Server, error) {
	srv := mcp.NewServer(&mcp.Implementation{Name: "mrinspect", Version: "0.0.0"}, nil)
	return &Server{deps: deps, srv: srv}, nil
}

// Run serves the MCP protocol over transport until ctx ends or the peer closes.
func (s *Server) Run(ctx context.Context, transport mcp.Transport) error {
	return s.srv.Run(ctx, transport)
}

// addProbeTool registers an extra tool named name whose handler calls fn,
// through the same panic-catching wrapper the production tools use. Test hook.
// STUB (T4 RED): registers a tool that never calls fn and has no recovery.
func (s *Server) addProbeTool(name string, fn func(ctx context.Context) (string, error)) {
	type probeIn struct{}
	type probeOut struct{}
	mcp.AddTool(s.srv, &mcp.Tool{Name: name, Description: "probe"},
		func(_ context.Context, _ *mcp.CallToolRequest, _ probeIn) (*mcp.CallToolResult, probeOut, error) {
			return &mcp.CallToolResult{
				IsError: true,
				Content: []mcp.Content{&mcp.TextContent{Text: "stub: no panic recovery"}},
			}, probeOut{}, nil
		})
}
