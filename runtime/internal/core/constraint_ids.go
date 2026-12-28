package core

// ConstraintIDs returns the engineering constraint IDs in acceptance order.
func (c Contract) ConstraintIDs() []string {
	obligations := c.obligations()
	ids := make([]string, len(obligations))
	for i, obligation := range obligations {
		ids[i] = obligation.ID
	}
	return ids
}
