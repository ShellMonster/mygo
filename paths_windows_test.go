//go:build windows

package mygo

import (
	"path/filepath"
	"testing"
)

func TestKnownFolderIDs(t *testing.T) {
	tests := []struct {
		name PathName
		want knownFolderID
	}{
		{PathDesktop, knownFolderID{0xB4BFCC3A, 0xDB2C, 0x424C, [8]byte{0xB0, 0x29, 0x7F, 0xE9, 0x9A, 0x87, 0xC6, 0x41}}},
		{PathDocuments, knownFolderID{0xFDD39AD0, 0x238F, 0x46AF, [8]byte{0xAD, 0xB4, 0x6C, 0x85, 0x48, 0x03, 0x69, 0xC7}}},
		{PathDownloads, knownFolderID{0x374DE290, 0x123F, 0x4565, [8]byte{0x91, 0x64, 0x39, 0xC4, 0x92, 0x5E, 0x46, 0x7B}}},
		{PathMusic, knownFolderID{0x4BD8D571, 0x6D19, 0x48D3, [8]byte{0xBE, 0x97, 0x42, 0x22, 0x20, 0x08, 0x0E, 0x43}}},
		{PathPictures, knownFolderID{0x33E28130, 0x4E1E, 0x4676, [8]byte{0x83, 0x5A, 0x98, 0x39, 0x5C, 0x3B, 0xC3, 0xBB}}},
		{PathVideos, knownFolderID{0x18989B1D, 0x99B5, 0x455B, [8]byte{0x84, 0x1C, 0xAB, 0x7C, 0x74, 0xE4, 0xDD, 0xFC}}},
	}
	for _, test := range tests {
		got, ok := knownFolderIDFor(test.name)
		if !ok || got != test.want {
			t.Errorf("knownFolderIDFor(%q) = %#v, %v, want %#v, true", test.name, got, ok, test.want)
		}
	}
}

func TestUserDirKnownFolderOverrideAndFallback(t *testing.T) {
	home := `C:\Users\alice`
	lookup := knownFolderLookup
	knownFolderLookup = func(name PathName) string {
		if name == PathDownloads {
			return `D:\Downloads`
		}
		return ""
	}
	defer func() { knownFolderLookup = lookup }()
	if got := userDir(home, PathDownloads); got != `D:\Downloads` {
		t.Errorf("known folder = %q, want D:\\Downloads", got)
	}
	if got := userDir(home, PathMusic); got != filepath.Join(home, "Music") {
		t.Errorf("fallback = %q, want %q", got, filepath.Join(home, "Music"))
	}
}
