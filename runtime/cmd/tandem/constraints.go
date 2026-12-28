package main

import (
	"slices"

	"tandem.local/runtime/internal/core"
)

func queryConstraints(path string, id *string) (any, error) {
	if id != nil && *id == "" {
		return nil, invalidArguments
	}
	contract, err := core.LoadContract(path)
	if err != nil {
		return nil, invalidArguments
	}
	ids := contract.ConstraintIDs()
	if id != nil {
		return map[string]bool{"known": slices.Contains(ids, *id)}, nil
	}
	return map[string][]string{"ids": ids}, nil
}
