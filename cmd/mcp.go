package cmd

import (
	"context"
	"flag"
	"fmt"
	"path/filepath"

	"github.com/nlink-jp/mcptool/serve"

	"github.com/nlink-jp/gem-usage-lens/core/platform"
	"github.com/nlink-jp/gem-usage-lens/internal/mcpserver"
)

// runMCP serves the stored usage to an agent over stdio (ADR-0003) until the
// client closes the input. It takes no flags: it reads the one store every
// other command uses, and get_budget finds the config file where `budget` does.
func runMCP(args []string, version string) error {
	fs := flag.NewFlagSet("mcp", flag.ExitOnError)
	if err := fs.Parse(args); err != nil {
		return err
	}
	if fs.NArg() > 0 {
		return fmt.Errorf("mcp takes no arguments, got %q", fs.Arg(0))
	}
	dataDir, err := platform.DataDir()
	if err != nil {
		return err
	}
	s, err := mcpserver.New(filepath.Join(dataDir, "usage.db"), version)
	if err != nil {
		return err
	}
	return serve.Run(context.Background(), s, serve.Options{})
}
