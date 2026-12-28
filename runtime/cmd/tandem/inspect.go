package main

import "tandem.local/runtime/internal/core"

type contractSummary struct {
	ID       string   `json:"id"`
	Criteria []string `json:"criteria"`
	Depends  []string `json:"depends"`
	Files    []string `json:"files"`
}

func inspectContract(path string) (contractSummary, error) {
	contract, err := core.LoadContract(path)
	if err != nil {
		return contractSummary{}, diagnostic("cannot read a valid contract, check the YAML schema and unique criterion IDs")
	}
	ids := make([]string, len(contract.Criteria))
	for i, criterion := range contract.Criteria {
		ids[i] = criterion.ID
	}
	return contractSummary{
		ID:       contract.ID,
		Criteria: ids,
		Depends:  append([]string{}, contract.Depends...),
		Files:    append([]string{}, contract.Files...),
	}, nil
}
