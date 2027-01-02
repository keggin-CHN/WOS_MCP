//go:build windows

package main

import (
	"fmt"
	"log"
	"os"
	"syscall"
	"unsafe"
)

var (
	kernel32dll       = syscall.NewLazyDLL("kernel32.dll")
	procFreeConsole   = kernel32dll.NewProc("FreeConsole")
	shell32dll        = syscall.NewLazyDLL("shell32.dll")
	procShellExecuteW = shell32dll.NewProc("ShellExecuteW")
)

// isStdinPiped returns true if standard input is a pipe or regular file
// (e.g. launched by an MCP client like Claude Desktop / IDE over stdio),
// and false if it is connected to an interactive character device (console/terminal).
func isStdinPiped() bool {
	stat, err := os.Stdin.Stat()
	if err != nil {
		return false
	}
	return (stat.Mode() & os.ModeCharDevice) == 0
}

// detachConsole closes the console window this process was launched with
// (double-click on the .exe) while keeping the process running silently in the
// background. When launched by an MCP client over stdio pipes, it is skipped
// to avoid invalidating standard input/output handles.
func detachConsole() {
	if isStdinPiped() {
		return
	}
	r, _, err := procFreeConsole.Call()
	if r == 0 {
		log.Printf("[Main] FreeConsole failed: %v\n", err)
		return
	}
	log.Println("[Main] Console detached — running silently in background.")
}

// openLocalPathWithOS invokes ShellExecuteW directly on Windows so local file
// and folder paths containing Unicode, spaces, '#', or '%' open reliably without
// going through rundll32 / url.dll URL protocol parsing.
func openLocalPathWithOS(target string) error {
	verbPtr, err := syscall.UTF16PtrFromString("open")
	if err != nil {
		return err
	}
	filePtr, err := syscall.UTF16PtrFromString(target)
	if err != nil {
		return err
	}
	const swShowNormal = 1
	r, _, callErr := procShellExecuteW.Call(
		0,
		uintptr(unsafe.Pointer(verbPtr)),
		uintptr(unsafe.Pointer(filePtr)),
		0,
		0,
		uintptr(swShowNormal),
	)
	if r <= 32 {
		return fmt.Errorf("ShellExecuteW failed (code %d): %v", r, callErr)
	}
	return nil
}
