package mygo

import (
	"runtime"
	"testing"
)

func TestParseAccelerator(t *testing.T) {
	wantCmdOrCtrl := AcceleratorCtrl
	if runtime.GOOS == "darwin" || runtime.GOOS == "ios" {
		wantCmdOrCtrl = AcceleratorSuper
	}

	tests := []struct {
		name string
		in   string
		want Accelerator
	}{
		{"cmd or ctrl", "CmdOrCtrl+Q", Accelerator{wantCmdOrCtrl, "q"}},
		{"command or control", "CommandOrControl+Shift+Z", Accelerator{wantCmdOrCtrl | AcceleratorShift, "z"}},
		{"function key", "F11", Accelerator{0, "F11"}},
		{"alt function key", "Alt+F4", Accelerator{AcceleratorAlt, "F4"}},
		{"option command", "Option+Cmd+I", Accelerator{AcceleratorAlt | AcceleratorSuper, "i"}},
		{"plus key", "CmdOrCtrl++", Accelerator{wantCmdOrCtrl, "+"}},
		{"equals key", "CmdOrCtrl+=", Accelerator{wantCmdOrCtrl, "="}},
		{"return alias", "Shift+Return", Accelerator{AcceleratorShift, "Enter"}},
		{"case and spaces", "ctrl + shift + up", Accelerator{AcceleratorCtrl | AcceleratorShift, "Up"}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, err := ParseAccelerator(tt.in)
			if err != nil {
				t.Fatalf("ParseAccelerator(%q): %v", tt.in, err)
			}
			if got != tt.want {
				t.Errorf("ParseAccelerator(%q) = %+v, want %+v", tt.in, got, tt.want)
			}
		})
	}
}

func TestParseAcceleratorErrors(t *testing.T) {
	for _, in := range []string{
		"",
		"   ",
		"Ctrl+",
		"Hyper+A",
		"Ctrl+F25",
		"Ctrl+Foo",
		"Ctrl+A+B",
		"Ctrl",
		"Ctrl+Shift",
	} {
		if got, err := ParseAccelerator(in); err == nil {
			t.Errorf("ParseAccelerator(%q) = %+v, want error", in, got)
		}
	}
}

func TestValidAcceleratorMatchesParseAccelerator(t *testing.T) {
	for _, in := range []string{
		"CmdOrCtrl+Q",
		"CommandOrControl+Shift+Z",
		"Alt+F4",
		"Option+Cmd+I",
		"CmdOrCtrl++",
		"CmdOrCtrl+=",
		"Shift+Return",
		"F11",
		"",
		" ",
		"Ctrl+",
		"Hyper+A",
		"Ctrl+Foo",
		"Ctrl+A+B",
	} {
		_, err := ParseAccelerator(in)
		if got, want := ValidAccelerator(in), err == nil; got != want {
			t.Errorf("ValidAccelerator(%q) = %v, want %v", in, got, want)
		}
	}
}

func TestAcceleratorStringRoundTrip(t *testing.T) {
	for _, in := range []string{
		"CmdOrCtrl+Q",
		"CommandOrControl+Shift+Z",
		"Alt+F4",
		"Option+Cmd+I",
		"CmdOrCtrl++",
		"CmdOrCtrl+=",
		"Shift+Return",
		"F11",
	} {
		a, err := ParseAccelerator(in)
		if err != nil {
			t.Fatalf("ParseAccelerator(%q): %v", in, err)
		}
		canonical := a.String()
		got, err := ParseAccelerator(canonical)
		if err != nil {
			t.Fatalf("ParseAccelerator(%q), canonical form of %q: %v", canonical, in, err)
		}
		if got != a {
			t.Errorf("ParseAccelerator(%q) = %+v, want %+v", canonical, got, a)
		}
	}
}

func TestAcceleratorHas(t *testing.T) {
	a := Accelerator{Modifiers: AcceleratorCtrl | AcceleratorShift, Key: "k"}
	if !a.Has(AcceleratorCtrl) || !a.Has(AcceleratorShift) || !a.Has(AcceleratorCtrl|AcceleratorShift) {
		t.Errorf("Has did not report set modifiers for %+v", a)
	}
	if a.Has(AcceleratorAlt) {
		t.Errorf("Has reported unset modifier for %+v", a)
	}
}
