//go:build !darwin || !cgo

package awake

import "errors"

func Acquire() (release func() error, err error) {
	return nil, errors.New("preventing idle system sleep requires macOS with cgo")
}
