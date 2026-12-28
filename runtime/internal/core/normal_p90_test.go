package core

import (
	"fmt"
	"path/filepath"
	"slices"
	"testing"
)

func TestNormalBatchContracts(t *testing.T) {
	scope := []string{"preview.go", "preview_test.go"}
	for i := 11; i <= 22; i++ {
		name := filepath.Join("..", "..", "examples", "m8", fmt.Sprintf("d%d.yaml", i))
		c, err := LoadContract(name)
		if err != nil {
			t.Fatal(name, err)
		}
		if c.ID != fmt.Sprintf("D%d", i) || len(c.Depends) != 0 || len(c.Criteria) != 4 || !slices.Equal(c.Files, scope) {
			t.Fatal("unexpected Normal contract, dependencies or scope", name)
		}
		if _, err := c.scope(Policy{Allow: scope}); err != nil {
			t.Fatal(name, err)
		}
	}
}
