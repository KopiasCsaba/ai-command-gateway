//go:build live

package gw

import (
	"os"
	"path/filepath"
	"testing"
)

// copyBinary returns a private copy of the gateway binary named by
// GATEWAY_BINARY (set by make test-live).
func copyBinary(t *testing.T) string {
	t.Helper()
	source := os.Getenv("GATEWAY_BINARY")
	if source == "" {
		t.Fatal("GATEWAY_BINARY is not set; run make test-live")
	}
	path := filepath.Join(t.TempDir(), "ai-command-gateway")
	data, err := os.ReadFile(source)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, data, 0700); err != nil {
		t.Fatal(err)
	}
	return path
}
