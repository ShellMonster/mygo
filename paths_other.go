//go:build !windows

package mygo

func knownFolderPath(PathName) string { return "" }

var knownFolderLookup = knownFolderPath
