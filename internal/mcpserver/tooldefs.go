package mcpserver

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"strings"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

// ToolDefinition is one tool as the server itself advertises it.
type ToolDefinition struct {
	Name        string
	Description string
	InputSchema json.RawMessage
}

// ToolDefinitions returns the server's tool definitions sorted by name. It
// lists them from a throwaway in-memory server, so it needs no GitLab, AI key
// or environment variable. The server goroutine and the connection are gone
// when it returns, on every path.
func ToolDefinitions(ctx context.Context) ([]ToolDefinition, error) {
	// The ID only satisfies New's check; no tool is called, so it is never used.
	srv, err := New(Deps{MCP: Config{BotUserIDs: []int{1}}})
	if err != nil {
		return nil, fmt.Errorf("mcpserver: new server: %w", err)
	}

	ctx, cancel := context.WithCancel(ctx)
	serverTransport, clientTransport := mcp.NewInMemoryTransports()
	done := make(chan struct{})
	go func() {
		defer close(done)
		_ = srv.Run(ctx, serverTransport)
	}()
	// Cancel first so Run ends even when Connect failed; then wait for it.
	defer func() {
		cancel()
		<-done
	}()

	client := mcp.NewClient(&mcp.Implementation{Name: "mrinspect-tooldefs", Version: "0.0.0"}, nil)
	cs, err := client.Connect(ctx, clientTransport, nil)
	if err != nil {
		return nil, fmt.Errorf("mcpserver: connect in-memory client: %w", err)
	}
	defer func() { _ = cs.Close() }()

	res, err := cs.ListTools(ctx, nil)
	if err != nil {
		return nil, fmt.Errorf("mcpserver: list tools: %w", err)
	}

	defs := make([]ToolDefinition, 0, len(res.Tools))
	for _, tool := range res.Tools {
		schema, err := json.Marshal(tool.InputSchema)
		if err != nil {
			return nil, fmt.Errorf("mcpserver: marshal input schema of %s: %w", tool.Name, err)
		}
		defs = append(defs, ToolDefinition{Name: tool.Name, Description: tool.Description, InputSchema: schema})
	}
	slices.SortFunc(defs, func(a, b ToolDefinition) int { return strings.Compare(a.Name, b.Name) })
	return defs, nil
}
