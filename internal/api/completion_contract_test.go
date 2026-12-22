package api

import (
	"encoding/json"
	"strings"
	"testing"
)

// TestCompletionContract pins the advertised log_completion contract: the MCP
// set_reading_status schema and the OpenAPI PUT user-state docs must both allow
// status read and dnf, matching the runtime behavior.
func TestCompletionContract(t *testing.T) {
	t.Parallel()
	f := newMCPFixture(t)

	var list struct {
		Tools []struct {
			Name        string `json:"name"`
			InputSchema struct {
				Properties map[string]struct {
					Description string `json:"description"`
				} `json:"properties"`
			} `json:"inputSchema"`
		} `json:"tools"`
	}
	r := f.rpc(f.adminKey, "tools/list", map[string]any{})
	if r.Error != nil || json.Unmarshal(r.Result, &list) != nil {
		t.Fatalf("tools/list: %+v %s", r.Error, r.Result)
	}
	found := false
	for _, tl := range list.Tools {
		if tl.Name != "set_reading_status" {
			continue
		}
		found = true
		desc := tl.InputSchema.Properties["log_completion"].Description
		if !strings.Contains(desc, "read or dnf") {
			t.Fatalf("set_reading_status log_completion description = %q, want it to allow read or dnf", desc)
		}
	}
	if !found {
		t.Fatal("set_reading_status tool missing from tools/list")
	}

	spec, err := openAPIFS.ReadFile("openapi.yaml")
	if err != nil {
		t.Fatalf("read embedded openapi: %v", err)
	}
	text := string(spec)
	start := strings.Index(text, "  /works/{id}/user-state:")
	if start < 0 {
		t.Fatal("openapi missing /works/{id}/user-state")
	}
	block := text[start:]
	if end := strings.Index(block, "\n  /"); end > 0 {
		block = block[:end]
	}
	badIdx := strings.Index(block, `"400":`)
	if badIdx < 0 {
		t.Fatal("openapi PUT user-state missing 400 response")
	}
	badDesc := block[badIdx:]
	descIdx := strings.Index(badDesc, "description:")
	if descIdx < 0 {
		t.Fatal("openapi PUT user-state 400 response missing description")
	}
	badDesc = badDesc[descIdx:]
	if nl := strings.Index(badDesc, "\n"); nl > 0 {
		badDesc = badDesc[:nl]
	}
	if !strings.Contains(badDesc, "`status` `read` or `dnf`") {
		t.Fatalf("openapi PUT user-state 400 description = %q, want it to allow status read or dnf", badDesc)
	}
}
