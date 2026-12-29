package core

import (
	"errors"
	"slices"
	"strings"
)

// The project policy is a ceiling. An omitted files key retains the project
// scope. An explicitly empty or malformed list must never widen authority.
func (c Contract) scope(p Policy) ([]string, error) {
	if c.sequenceRequired() && p.CLI == "" {
		return nil, errors.New("sequence requires CLI mode")
	}
	if c.Files == nil {
		return p.Allow, nil
	}
	if err := validateFiles(c.Files); err != nil {
		return nil, err
	}
	for _, name := range c.Files {
		if !slices.Contains(p.Allow, name) {
			return nil, errors.New("contract outside approved files")
		}
	}
	return c.Files, nil
}

// Priority may change during queueing. The confirmed contract, its exact
// file set and dependency list, the policy and the start time may not.
func confirmation(id string, confirmed int64, policy string, raw []byte) string {
	return hash(encode(struct {
		ID               string
		Confirmed        int64
		Policy, Contract string
	}{id, confirmed, policy, hash(raw)}))
}
func verifyConfirmation(q reader, id string, confirmed int64, policy string, raw []byte) error {
	var seal string
	if err := q.QueryRow("SELECT seal FROM confirmations WHERE id=?", id).Scan(&seal); err != nil || seal != confirmation(id, confirmed, policy, raw) {
		return errors.New("missing or changed confirmation")
	}
	return nil
}

func (c Contract) sequenceRequired() bool {
	return strings.HasPrefix(strings.TrimSpace(c.Interface), "[sequence]")
}

const sequenceGuide = ` The [sequence] marker requires an actual linked CLI scenario. POST JSON to TANDEM_ORIGIN + "/sequence", for example {"steps":[{"args":["encode"],"input":"data"},{"args":["decode","@input"],"from":1}]}. The response is an ordered JSON array of exit/stdout/stderr records. Use 2 to 8 steps, args required (possibly []), at least one from referencing the 1-based index of an earlier step. Its exact stdout becomes stdin and @input instead of input. No other shared state. Nonzero exits are observations. Limit the entire probe to 64 invocations. Check every intermediate and final exit and both streams independently against the contract, including error behavior. A digest alone is not evidence of correctness. Keep all criterion subtests.`
