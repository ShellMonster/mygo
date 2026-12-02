//go:build windows

package mygo

import (
	"unsafe"

	windowsapi "golang.org/x/sys/windows"
)

type knownFolderID struct {
	Data1 uint32
	Data2 uint16
	Data3 uint16
	Data4 [8]byte
}

var (
	shell32                      = windowsapi.NewLazySystemDLL("shell32.dll")
	ole32                        = windowsapi.NewLazySystemDLL("ole32.dll")
	procSHGetKnownFolderPath     = shell32.NewProc("SHGetKnownFolderPath")
	procKnownFolderCoTaskMemFree = ole32.NewProc("CoTaskMemFree")
	knownFolderLookup            = shGetKnownFolderPath
)

func knownFolderIDFor(name PathName) (knownFolderID, bool) {
	switch name {
	case PathDesktop:
		return knownFolderID{0xB4BFCC3A, 0xDB2C, 0x424C, [8]byte{0xB0, 0x29, 0x7F, 0xE9, 0x9A, 0x87, 0xC6, 0x41}}, true
	case PathDocuments:
		return knownFolderID{0xFDD39AD0, 0x238F, 0x46AF, [8]byte{0xAD, 0xB4, 0x6C, 0x85, 0x48, 0x03, 0x69, 0xC7}}, true
	case PathDownloads:
		return knownFolderID{0x374DE290, 0x123F, 0x4565, [8]byte{0x91, 0x64, 0x39, 0xC4, 0x92, 0x5E, 0x46, 0x7B}}, true
	case PathMusic:
		return knownFolderID{0x4BD8D571, 0x6D19, 0x48D3, [8]byte{0xBE, 0x97, 0x42, 0x22, 0x20, 0x08, 0x0E, 0x43}}, true
	case PathPictures:
		return knownFolderID{0x33E28130, 0x4E1E, 0x4676, [8]byte{0x83, 0x5A, 0x98, 0x39, 0x5C, 0x3B, 0xC3, 0xBB}}, true
	case PathVideos:
		return knownFolderID{0x18989B1D, 0x99B5, 0x455B, [8]byte{0x84, 0x1C, 0xAB, 0x7C, 0x74, 0xE4, 0xDD, 0xFC}}, true
	default:
		return knownFolderID{}, false
	}
}

func shGetKnownFolderPath(name PathName) string {
	folderID, ok := knownFolderIDFor(name)
	if !ok || procSHGetKnownFolderPath.Find() != nil {
		return ""
	}
	var path *uint16
	result, _, _ := procSHGetKnownFolderPath.Call(
		uintptr(unsafe.Pointer(&folderID)),
		0,
		0,
		uintptr(unsafe.Pointer(&path)),
	)
	if path != nil {
		defer procKnownFolderCoTaskMemFree.Call(uintptr(unsafe.Pointer(path)))
	}
	if result != 0 || path == nil {
		return ""
	}
	return windowsapi.UTF16PtrToString(path)
}
