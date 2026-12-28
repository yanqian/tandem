//go:build !darwin

package codex

import (
	"context"
	"errors"
)

func (Client) run(context.Context, []byte, []byte) ([]byte, []byte, error) {
	return nil, nil, errors.New("Codex isolation requires macOS sandbox-exec")
}
