//go:build !darwin || !cgo

package awake

import "testing"

func TestUnsupported(t *testing.T) {
	if release, err := Acquire(); err == nil || release != nil {
		t.Fatal("unsupported platform accepted an idle sleep assertion")
	}
}
