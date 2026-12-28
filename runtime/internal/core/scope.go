package core

import (
	"errors"
	"slices"
)

// The project policy is a ceiling. An omitted files key retains the project
// scope. An explicitly empty or malformed list must never widen authority.
func (c Contract) scope(p Policy) ([]string, error) {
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
