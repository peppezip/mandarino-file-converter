//go:build windows

package main

import (
	"path/filepath"
	"runtime"
	"strings"
	"syscall"
	"unicode/utf16"
	"unsafe"
)

// The "Open" dialog used by "Add" on a PDF, to choose the documents that go
// at its end. It is the standard Windows dialog (GetOpenFileNameW), with
// multiple selection.

var (
	comdlg32              = syscall.NewLazyDLL("comdlg32.dll")
	pGetOpenFileNameW     = comdlg32.NewProc("GetOpenFileNameW")
	pAttachThreadInput    = user32.NewProc("AttachThreadInput")
	pDestroyWindow        = user32.NewProc("DestroyWindow")
	pSetLayeredWindowAttr = user32.NewProc("SetLayeredWindowAttributes")
	pGetCurrentThreadId   = kernel32.NewProc("GetCurrentThreadId")
)

// openFileNameW is OPENFILENAMEW (commdlg.h); Go lays it out like C on x64 (152 bytes).
type openFileNameW struct {
	StructSize    uint32
	Owner         uintptr
	Instance      uintptr
	Filter        *uint16
	CustomFilter  *uint16
	MaxCustFilter uint32
	FilterIndex   uint32
	File          *uint16
	MaxFile       uint32
	FileTitle     *uint16
	MaxFileTitle  uint32
	InitialDir    *uint16
	Title         *uint16
	Flags         uint32
	FileOffset    uint16
	FileExtension uint16
	DefExt        *uint16
	CustData      uintptr
	Hook          uintptr
	TemplateName  *uint16
	Reserved      uintptr
	Reserved2     uint32
	FlagsEx       uint32
}

const (
	ofnHideReadOnly     = 0x00000004
	ofnNoChangeDir      = 0x00000008
	ofnAllowMultiSelect = 0x00000200
	ofnPathMustExist    = 0x00000800
	ofnFileMustExist    = 0x00001000
	ofnExplorer         = 0x00080000
	wsVisible           = 0x10000000
	lwaAlpha            = 0x2
)

// chooseFiles shows the Open dialog centred near (cx, cy) and returns the
// chosen files (nil if the user cancels). It blocks, so call it from its own
// goroutine: it locks the goroutine to an OS thread for the dialog's message loop.
func chooseFiles(title, dir string, exts []string, cx, cy int) []string {
	runtime.LockOSThread()
	defer runtime.UnlockOSThread()
	pOleInitialize.Call(0) // the dialog hosts Explorer views: it needs COM on this thread

	owner := focusOwner(cx, cy)
	if owner != 0 {
		defer pDestroyWindow.Call(owner)
	}

	// Filter pairs: "description\0pattern\0 ... \0"
	var pats []string
	for _, e := range exts {
		pats = append(pats, "*."+e)
	}
	filter := utf16.Encode([]rune("PDF and images\x00" + strings.Join(pats, ";") + "\x00PDF\x00*.pdf\x00All files\x00*.*\x00\x00"))

	buf := make([]uint16, 32768) // receives "folder\0name1\0name2\0\0" (or one full path)
	ofn := openFileNameW{
		Owner:       owner,
		Filter:      &filter[0],
		FilterIndex: 1,
		File:        &buf[0],
		MaxFile:     uint32(len(buf)),
		InitialDir:  utf16p(dir),
		Title:       utf16p(title),
		Flags:       ofnExplorer | ofnAllowMultiSelect | ofnFileMustExist | ofnPathMustExist | ofnHideReadOnly | ofnNoChangeDir,
	}
	ofn.StructSize = uint32(unsafe.Sizeof(ofn))
	if r, _, _ := pGetOpenFileNameW.Call(uintptr(unsafe.Pointer(&ofn))); r == 0 {
		return nil // cancelled (or the selection did not fit in the buffer)
	}
	return parseMultiSelect(buf)
}

// parseMultiSelect splits the dialog's result: a single full path, or the
// folder followed by the names of the files chosen in it.
func parseMultiSelect(buf []uint16) []string {
	var parts []string
	start := 0
	for i, c := range buf {
		if c != 0 {
			continue
		}
		if i == start { // empty string = end of the list
			break
		}
		parts = append(parts, string(utf16.Decode(buf[start:i])))
		start = i + 1
	}
	switch len(parts) {
	case 0:
		return nil
	case 1:
		return parts
	}
	out := make([]string, 0, len(parts)-1)
	for _, name := range parts[1:] {
		out = append(out, filepath.Join(parts[0], name))
	}
	return out
}

// focusOwner creates an invisible 1x1 window at (cx, cy) and brings it to the
// foreground, so that the dialog owned by it opens in front of File Explorer
// and centred where the user was working.
//
// Windows only lets the program that received the last input change the
// foreground window; after a drag & drop that is Explorer, not Mandarino. The
// usual way around it is to share Explorer's input state for a moment
// (AttachThreadInput) while calling SetForegroundWindow.
func focusOwner(cx, cy int) uintptr {
	hwnd, _, _ := pCreateWindowExW.Call(
		WS_EX_TOOLWINDOW|WS_EX_LAYERED,
		up(utf16p("STATIC")), up(utf16p("Mandarino")), WS_POPUP|wsVisible,
		uintptr(cx), uintptr(cy), 1, 1, 0, 0, 0, 0)
	if hwnd == 0 {
		return 0
	}
	pSetLayeredWindowAttr.Call(hwnd, 0, 0, lwaAlpha) // fully transparent
	me, _, _ := pGetCurrentThreadId.Call()
	fg, _, _ := pGetForegroundWindow.Call()
	other, _, _ := pGetWindowThreadProcessId.Call(fg, 0)
	if other != 0 && other != me {
		pAttachThreadInput.Call(me, other, 1)
		pSetForegroundWindow.Call(hwnd)
		pAttachThreadInput.Call(me, other, 0)
	} else {
		pSetForegroundWindow.Call(hwnd)
	}
	return hwnd
}
