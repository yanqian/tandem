package core

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"strings"
)

var ErrTestPathReserved = errors.New("new test path reserved by an unfinished job")

// Both entry points hold SQLite's immediate writer transaction from this
// check through insertion. Only explicitly selected new tests are exclusive.
// A missing files list is the policy ceiling, not a claim on every file.
func checkTestReservations(ctx context.Context, tx *sql.Tx, features []Contract) error {
	tests := make(map[string]bool)
	for _, feature := range features {
		for _, name := range feature.Files {
			if strings.HasSuffix(name, "_test.go") {
				tests[strings.ToLower(name)] = true
			}
		}
	}
	if len(tests) == 0 {
		return nil
	}

	rows, err := tx.QueryContext(ctx, `SELECT j.id,j.confirmed,j.policy,j.contract,c.seal
 FROM jobs j LEFT JOIN confirmations c USING(id)
 WHERE j.state IN ('queued','active','blocked')`)
	if err != nil {
		return err
	}
	defer rows.Close()
	for rows.Next() {
		var id, policy, seal string
		var confirmed int64
		var raw []byte
		var pending Contract
		if err := rows.Scan(&id, &confirmed, &policy, &raw, &seal); err != nil {
			return err
		}
		if seal != confirmation(id, confirmed, policy, raw) || json.Unmarshal(raw, &pending) != nil ||
			pending.ID != id || pending.validate() != nil || !bytes.Equal(raw, encode(pending)) {
			return errors.New("cannot verify unfinished job scope")
		}
		for _, name := range pending.Files {
			if tests[strings.ToLower(name)] {
				return ErrTestPathReserved
			}
		}
	}
	return rows.Err()
}
