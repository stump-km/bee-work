package main

import (
	"bytes"
	"strings"
	"testing"
)

func TestAuditLogSanitizesControlCharactersAndBoundsFields(t *testing.T) {
	var output bytes.Buffer
	audit := &Audit{out: &output}
	audit.Log("client\nforged=true", "POST\rDELETE", "tool\tspoof", "/mcp\n/path", 200)

	line := strings.TrimSuffix(output.String(), "\n")
	if strings.ContainsAny(line, "\r\n\t") {
		t.Fatalf("audit line contains control characters: %q", line)
	}
	if strings.Contains(line, "forged=true") || strings.Contains(line, "DELETE") {
		t.Fatalf("audit fields injected additional log content: %q", line)
	}
	if strings.Count(output.String(), "\n") != 1 {
		t.Fatalf("audit call emitted multiple lines: %q", output.String())
	}

	long := safeAuditField(strings.Repeat("x", 1000))
	if len(long) > 256 { t.Fatalf("audit field length=%d, want <=256", len(long)) }
}
