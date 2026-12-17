package cmd

import "testing"

// A misspelt flag or a stray word must not be served past.
func TestRunMCP_RefusesArguments(t *testing.T) {
	if err := runMCP([]string{"serve"}, "test"); err == nil {
		t.Error("mcp with an argument must be an error")
	}
}
