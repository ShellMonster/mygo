package mygo

import (
	"runtime"

	internalaccelerator "github.com/egoist/mygo/internal/accelerator"
)

// AcceleratorModifiers is the set of modifier keys in an Accelerator.
type AcceleratorModifiers uint8

// Accelerator modifier keys.
const (
	AcceleratorSuper AcceleratorModifiers = 1 << iota
	AcceleratorCtrl
	AcceleratorAlt
	AcceleratorShift
)

// Accelerator is a parsed keyboard accelerator. Key is either a single
// character or one of the named keys accepted by ParseAccelerator.
type Accelerator struct {
	Modifiers AcceleratorModifiers
	Key       string
}

// Has reports whether all modifiers in m are set.
func (a Accelerator) Has(m AcceleratorModifiers) bool {
	return a.Modifiers&m == m
}

// String formats the accelerator in canonical form.
func (a Accelerator) String() string {
	return internalaccelerator.Accelerator{
		Modifiers: internalaccelerator.Modifiers(a.Modifiers),
		Key:       a.Key,
	}.String()
}

// ParseAccelerator parses an accelerator such as "CmdOrCtrl+Shift+N".
// CmdOrCtrl and other platform-dependent modifiers are resolved for the
// current GOOS. The returned Accelerator's String method gives its canonical
// form for that platform.
func ParseAccelerator(s string) (Accelerator, error) {
	a, err := internalaccelerator.Parse(s, runtime.GOOS)
	if err != nil {
		return Accelerator{}, err
	}
	return Accelerator{
		Modifiers: AcceleratorModifiers(a.Modifiers),
		Key:       a.Key,
	}, nil
}

// ValidAccelerator reports whether s is a valid accelerator for the current
// GOOS.
func ValidAccelerator(s string) bool {
	_, err := ParseAccelerator(s)
	return err == nil
}
