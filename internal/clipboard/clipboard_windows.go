package clipboard

import (
	"context"
	"runtime"
	"time"
	"unsafe"

	"golang.org/x/sys/windows"
)

var (
	user           = windows.NewLazySystemDLL("user32.dll")
	kernel         = windows.NewLazySystemDLL("kernel32.dll")
	sequence       = user.NewProc("GetClipboardSequenceNumber")
	openClipboard  = user.NewProc("OpenClipboard")
	closeClipboard = user.NewProc("CloseClipboard")
	emptyClipboard = user.NewProc("EmptyClipboard")
	getData        = user.NewProc("GetClipboardData")
	setData        = user.NewProc("SetClipboardData")
	hasFormat      = user.NewProc("IsClipboardFormatAvailable")
	createWindow   = user.NewProc("CreateWindowExW")
	destroyWindow  = user.NewProc("DestroyWindow")
	alloc          = kernel.NewProc("GlobalAlloc")
	free           = kernel.NewProc("GlobalFree")
	size           = kernel.NewProc("GlobalSize")
	lock           = kernel.NewProc("GlobalLock")
	unlock         = kernel.NewProc("GlobalUnlock")
	moveMemory     = kernel.NewProc("RtlMoveMemory")
)

const unicodeText = 13 // CF_UNICODETEXT

type board struct {
	seen    uintptr
	private []uintptr
}

func Available() bool { return true }

func Open(context.Context) Board {
	b := &board{}
	for _, name := range []string{"ExcludeClipboardContentFromMonitorProcessing", "Clipboard Viewer Ignore", "CanIncludeInClipboardHistory", "CanUploadToCloudClipboard"} {
		id, _, _ := user.NewProc("RegisterClipboardFormatW").Call(uintptr(unsafe.Pointer(windows.StringToUTF16Ptr(name))))
		if id != 0 {
			b.private = append(b.private, id)
		}
	}
	b.seen, _, _ = sequence.Call()
	return b
}

func (b *board) Next(ctx context.Context) string {
	n, _, _ := sequence.Call()
	if n == b.seen || ctx.Err() != nil {
		return ""
	}
	runtime.LockOSThread()
	defer runtime.UnlockOSThread()
	if ok, _, _ := openClipboard.Call(0); ok == 0 {
		return ""
	}
	defer closeClipboard.Call()
	b.seen, _, _ = sequence.Call()
	for _, id := range b.private {
		if present, _, _ := hasFormat.Call(id); present != 0 {
			return ""
		}
	}
	h, _, _ := getData.Call(unicodeText)
	return readUnicode(h)
}

func readUnicode(h uintptr) string {
	if h == 0 {
		return ""
	}
	bytes, _, _ := size.Call(h)
	if bytes < 2 {
		return ""
	}
	ptr, _, _ := lock.Call(h)
	if ptr == 0 {
		return ""
	}
	defer unlock.Call(h)
	buf := make([]uint16, min(bytes/2, MaxBytes+1))
	moveMemory.Call(uintptr(unsafe.Pointer(&buf[0])), ptr, uintptr(len(buf)*2))
	return windows.UTF16ToString(buf)
}

func newUnicode(text string) uintptr {
	data, err := windows.UTF16FromString(text)
	if err != nil {
		return 0
	}
	bytes := uintptr(2 * len(data))
	h, _, _ := alloc.Call(2, bytes) // GMEM_MOVEABLE
	if h == 0 {
		return 0
	}
	ptr, _, _ := lock.Call(h)
	if ptr == 0 {
		free.Call(h)
		return 0
	}
	moveMemory.Call(ptr, uintptr(unsafe.Pointer(&data[0])), bytes)
	unlock.Call(h)
	return h
}

func ownerWindow() uintptr {
	class := windows.StringToUTF16Ptr("STATIC")
	hwnd, _, _ := createWindow.Call(0, uintptr(unsafe.Pointer(class)), 0, 0, 0, 0, 0, 0, ^uintptr(2), 0, 0, 0)
	return hwnd
}

func (b *board) Write(ctx context.Context, text string) {
	runtime.LockOSThread()
	defer runtime.UnlockOSThread()
	// EmptyClipboard needs an owner. Use a message-only window on this thread.
	hwnd := ownerWindow()
	if hwnd == 0 {
		return
	}
	defer destroyWindow.Call(hwnd)
	for attempt := 0; ; attempt++ {
		if ctx.Err() != nil {
			return
		}
		if ok, _, _ := openClipboard.Call(hwnd); ok != 0 {
			break
		}
		if attempt == 5 {
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	defer closeClipboard.Call()
	h := newUnicode(text)
	if h == 0 {
		return
	}
	if ok, _, _ := emptyClipboard.Call(); ok != 0 {
		if result, _, _ := setData.Call(unicodeText, h); result != 0 {
			b.seen, _, _ = sequence.Call()
			return // Windows owns h.
		}
	}
	free.Call(h)
}
