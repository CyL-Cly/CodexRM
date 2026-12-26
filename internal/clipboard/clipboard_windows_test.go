package clipboard

import (
	"runtime"
	"testing"

	"golang.org/x/sys/windows"
)

// Exercise the native memory and owner window without replacing the user's clipboard.
func TestWindowsClipboardPrimitives(t *testing.T) {
	for _, proc := range []*windows.LazyProc{openClipboard, closeClipboard, emptyClipboard, getData, setData, sequence, hasFormat} {
		if err := proc.Find(); err != nil {
			t.Fatal(err)
		}
	}
	runtime.LockOSThread()
	defer runtime.UnlockOSThread()
	hwnd := ownerWindow()
	if hwnd == 0 {
		t.Fatal("failed to create clipboard owner")
	}
	defer destroyWindow.Call(hwnd)
	const text = "  📋剪贴板\r\n"
	h := newUnicode(text)
	if h == 0 {
		t.Fatal("failed to allocate clipboard data")
	}
	defer free.Call(h)
	if readUnicode(h) != text {
		t.Fatal("CF_UNICODETEXT round trip failed")
	}
	if newUnicode("a\x00b") != 0 {
		t.Fatal("embedded NUL accepted")
	}
}
