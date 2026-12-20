//go:build !windows

package main

import (
	"os"
	"strings"
)

func demoFileType(info os.FileInfo) os.FileMode { return info.Mode().Type() }

func quoteDemoPath(path string) string {
	return "'" + strings.ReplaceAll(path, "'", "'\\''") + "'"
}

func demoCommand(dir string, args []string) string {
	return "DOCBANK_HOME=" + quoteDemoPath(dir) + " docbank " + strings.Join(args, " ")
}
