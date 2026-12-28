package core

import (
	"os"

	"tandem.local/runtime/internal/gocheck"
)

// Only a sandboxed core test process needs the outer verifier to perform
// the fixed checks which would otherwise require a second sandbox-exec.
func init() {
	if endpoint := os.Getenv("TANDEM_FIXTURE_RELAY"); endpoint != "" {
		os.Unsetenv("TANDEM_FIXTURE_RELAY")
		gocheck.InstallFixtureRelay(endpoint)
	}
}
