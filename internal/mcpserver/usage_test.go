package mcpserver

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/nlink-jp/mcptool"
)

// The manual and the server say the same thing: every tool, argument, listed
// value and error code of one is in the other.
func TestUsageMatchesTheServer(t *testing.T) {
	tools := newFixture(t).server(t).Tools()
	if len(tools) != 4 {
		t.Fatalf("%d tools, want the 4 of ADR-0003", len(tools))
	}
	for _, tl := range tools {
		if !strings.Contains(usageMarkdown, "`"+tl.Name+"`") {
			t.Errorf("the manual does not name %s", tl.Name)
		}
		var sch struct {
			Properties map[string]struct {
				Enum  []string `json:"enum"`
				Items struct {
					Enum []string `json:"enum"`
				} `json:"items"`
			} `json:"properties"`
		}
		if err := json.Unmarshal(tl.InputSchema, &sch); err != nil {
			t.Fatal(err)
		}
		for name, p := range sch.Properties {
			for _, v := range append(append([]string{name}, p.Enum...), p.Items.Enum...) {
				if !strings.Contains(usageMarkdown, "`"+v+"`") {
					t.Errorf("%s: the manual does not name %q", tl.Name, v)
				}
			}
		}
	}

	codes := map[string]bool{mcptool.CodeInvalidArguments: true, mcptool.CodeInternal: true,
		CodeNoData: true, CodeStoreOutdated: true, CodeStoreUnreadable: true, CodeTooLarge: true, CodeConfigInvalid: true}
	_, table, ok := strings.Cut(usageMarkdown, "| `code` |")
	if !ok {
		t.Fatal("the manual has no error table")
	}
	for _, line := range strings.Split(table, "\n") {
		if cell, ok := strings.CutPrefix(line, "| `"); ok {
			code, _, _ := strings.Cut(cell, "`")
			if !codes[code] {
				t.Errorf("the table lists %q, which no tool answers", code)
			}
			delete(codes, code)
		}
	}
	for code := range codes {
		t.Errorf("the table has no row for %q", code)
	}
}

// get_usage reads as "get the usage". Its description says otherwise first.
func TestGetUsageSaysWhatItIsNot(t *testing.T) {
	for _, tl := range newFixture(t).server(t).Tools() {
		if tl.Name == "get_usage" {
			first, _, _ := strings.Cut(tl.Description, ". ")
			if !strings.Contains(first, "manual") || !strings.Contains(first, "not the token usage") {
				t.Errorf("first sentence: %q", first)
			}
		}
	}
}
