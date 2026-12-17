package main

import (
	"os"
	"strings"
	"syscall"
)

// Some reparse points look like ordinary directories or files to FileMode.
func demoFileType(info os.FileInfo) os.FileMode {
	data, ok := info.Sys().(*syscall.Win32FileAttributeData)
	if !ok || data.FileAttributes&syscall.FILE_ATTRIBUTE_REPARSE_POINT != 0 {
		return os.ModeIrregular
	}
	return info.Mode().Type()
}

func quoteDemoPath(path string) string {
	return "'" + strings.ReplaceAll(path, "'", "''") + "'"
}

// Restore the previous selection even if the PowerShell command fails.
func demoCommand(dir string, args []string) string {
	return "& { $previous = $env:DOCBANK_HOME; try { $env:DOCBANK_HOME=" + quoteDemoPath(dir) +
		"; docbank " + strings.Join(args, " ") + " } finally { $env:DOCBANK_HOME = $previous } }"
}
