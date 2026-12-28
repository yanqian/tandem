//go:build cgo

// Package awake holds a temporary idle-sleep assertion for active work.
package awake

/*
#cgo LDFLAGS: -framework IOKit -framework CoreFoundation
#include <IOKit/pwr_mgt/IOPMLib.h>

static IOReturn acquireIdleAssertion(IOPMAssertionID *id) {
    return IOPMAssertionCreateWithName(kIOPMAssertPreventUserIdleSystemSleep,
        kIOPMAssertionLevelOn, CFSTR("Tandem worker processing a requirement"), id);
}
*/
import "C"

import (
	"fmt"
	"sync"
)

// Acquire inhibits idle system sleep only. The caller must defer release on
// success. macOS also drops the process-owned assertion if the worker dies.
func Acquire() (release func() error, err error) {
	var id C.IOPMAssertionID
	if rc := C.acquireIdleAssertion(&id); rc != C.kIOReturnSuccess {
		return nil, fmt.Errorf("acquire idle sleep assertion: IOKit 0x%08x", uint32(rc))
	}
	return sync.OnceValue(func() error {
		if rc := C.IOPMAssertionRelease(id); rc != C.kIOReturnSuccess {
			return fmt.Errorf("release idle sleep assertion: IOKit 0x%08x", uint32(rc))
		}
		return nil
	}), nil
}
