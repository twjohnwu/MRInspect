// Package toolselecteval measures how often a model picks the right MCP tool
// and fills its key arguments, scoring recorded responses against labelled
// questions.
package toolselecteval

// Question is one labelled request of the tool-selection question bank.
type Question struct {
	ID, Lang, Prompt, Tool string
	Args                   map[string]any // converted to JSON values at load time
}
