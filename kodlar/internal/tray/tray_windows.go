//go:build windows

package tray

import (
	"context"
	_ "embed"
	"os"
	"runtime"
	"sync"
	"syscall"
	"unsafe"
)

//go:embed icon.png
var iconPNG []byte

// Options configures the Windows system tray icon and its actions.
type Options struct {
	Tooltip    string
	WebURL     string
	ArchiveDir string
	OnQuit     func()
}

var (
	modKernel32 = syscall.NewLazyDLL("kernel32.dll")
	modUser32   = syscall.NewLazyDLL("user32.dll")
	modShell32  = syscall.NewLazyDLL("shell32.dll")

	procAttachConsole      = modKernel32.NewProc("AttachConsole")
	procGetStdHandle       = modKernel32.NewProc("GetStdHandle")
	procGetModuleHandleW   = modKernel32.NewProc("GetModuleHandleW")
	procRegisterClassExW   = modUser32.NewProc("RegisterClassExW")
	procCreateWindowExW    = modUser32.NewProc("CreateWindowExW")
	procDefWindowProcW     = modUser32.NewProc("DefWindowProcW")
	procDestroyWindow      = modUser32.NewProc("DestroyWindow")
	procGetMessageW        = modUser32.NewProc("GetMessageW")
	procTranslateMessage   = modUser32.NewProc("TranslateMessage")
	procDispatchMessageW   = modUser32.NewProc("DispatchMessageW")
	procPostMessageW       = modUser32.NewProc("PostMessageW")
	procPostQuitMessage    = modUser32.NewProc("PostQuitMessage")
	procRegisterWindowMsgW = modUser32.NewProc("RegisterWindowMessageW")
	procCreateIconFromRes  = modUser32.NewProc("CreateIconFromResourceEx")
	procLoadIconW          = modUser32.NewProc("LoadIconW")
	procDestroyIcon        = modUser32.NewProc("DestroyIcon")
	procCreatePopupMenu    = modUser32.NewProc("CreatePopupMenu")
	procAppendMenuW        = modUser32.NewProc("AppendMenuW")
	procDestroyMenu        = modUser32.NewProc("DestroyMenu")
	procSetForegroundWnd   = modUser32.NewProc("SetForegroundWindow")
	procGetCursorPos       = modUser32.NewProc("GetCursorPos")
	procTrackPopupMenu     = modUser32.NewProc("TrackPopupMenu")
	procShellNotifyIconW   = modShell32.NewProc("Shell_NotifyIconW")
	procShellExecuteW      = modShell32.NewProc("ShellExecuteW")
)

const (
	attachParentProcess = ^uintptr(0) // (DWORD)-1
	stdOutputHandle     = ^uintptr(10)
	stdErrorHandle      = ^uintptr(11)

	nimAdd    = 0x00000000
	nimDelete = 0x00000002

	nifMessage = 0x00000001
	nifIcon    = 0x00000002
	nifTip     = 0x00000004

	wmNull        = 0x0000
	wmDestroy     = 0x0002
	wmClose        = 0x0010
	wmCommand      = 0x0111
	wmUser         = 0x0400
	wmTrayIcon     = wmUser + 1
	wmLButtonUp    = 0x0202
	wmLButtonDbl   = 0x0203
	wmRButtonUp    = 0x0205
	wmContextMenu  = 0x007B

	mfString    = 0x00000000
	mfSeparator = 0x00000800

	tpmRightAlign   = 0x0008
	tpmBottomAlign  = 0x0020
	tpmReturnCmd    = 0x0100
	tpmNonotify     = 0x0080
	lrDefaultColor  = 0x0000
	idiApplication  = 32512

	cmdOpenWeb     = 1001
	cmdOpenArchive = 1002
	cmdQuit        = 1003
)

type wndClassExW struct {
	CbSize        uint32
	Style         uint32
	LpfnWndProc   uintptr
	CbClsExtra    int32
	CbWndExtra    int32
	HInstance     uintptr
	HIcon         uintptr
	HCursor       uintptr
	HbrBackground uintptr
	LpszMenuName  *uint16
	LpszClassName *uint16
	HIconSm       uintptr
}

type point struct {
	X int32
	Y int32
}

type winMsg struct {
	HWnd    uintptr
	Message uint32
	WParam  uintptr
	LParam  uintptr
	Time    uint32
	Pt      point
}

type notifyIconDataW struct {
	CbSize           uint32
	HWnd             uintptr
	UID              uint32
	UFlags           uint32
	UCallbackMessage uint32
	HIcon            uintptr
	SzTip            [128]uint16
	DwState          uint32
	DwStateMask      uint32
	SzInfo           [256]uint16
	UVersion         uint32
	SzInfoTitle      [64]uint16
	DwInfoFlags      uint32
	GuidItem         [16]byte
	HBalloonIcon     uintptr
}

var (
	activeMu          sync.Mutex
	activeOpts        Options
	activeNID         notifyIconDataW
	msgTaskbarCreated uint32
)

// AttachConsoleIfCLI hooks stdout/stderr back to the parent terminal when a windowsgui
// binary is invoked with CLI arguments from cmd.exe or PowerShell.
func AttachConsoleIfCLI() {
	if len(os.Args) <= 1 {
		return
	}
	ret, _, _ := procAttachConsole.Call(attachParentProcess)
	if ret == 0 {
		return
	}
	if h, _, _ := procGetStdHandle.Call(stdOutputHandle); h != 0 && h != uintptr(syscall.InvalidHandle) {
		os.Stdout = os.NewFile(h, "stdout")
	}
	if h, _, _ := procGetStdHandle.Call(stdErrorHandle); h != 0 && h != uintptr(syscall.InvalidHandle) {
		os.Stderr = os.NewFile(h, "stderr")
	}
}

// Supported reports that Windows native system tray is available.
func Supported() bool { return true }

// OpenURL opens a URL in the default Windows browser without flashing a console.
func OpenURL(u string) {
	verb, _ := syscall.UTF16PtrFromString("open")
	target, _ := syscall.UTF16PtrFromString(u)
	_, _, _ = procShellExecuteW.Call(0, uintptr(unsafe.Pointer(verb)), uintptr(unsafe.Pointer(target)), 0, 0, 1)
}

// OpenFolder opens a directory in Windows File Explorer.
func OpenFolder(dir string) {
	verb, _ := syscall.UTF16PtrFromString("explore")
	target, _ := syscall.UTF16PtrFromString(dir)
	_, _, _ = procShellExecuteW.Call(0, uintptr(unsafe.Pointer(verb)), uintptr(unsafe.Pointer(target)), 0, 0, 1)
}

// Run displays the AV tray icon in the Windows notification area and runs the Win32
// message loop until the user clicks Quit or ctx is cancelled.
func Run(ctx context.Context, opts Options) {
	runtime.LockOSThread()
	defer runtime.UnlockOSThread()

	if opts.Tooltip == "" {
		opts.Tooltip = "arkvid — Çevrimdışı Video Arşivi"
	}

	activeMu.Lock()
	activeOpts = opts
	activeMu.Unlock()

	hInst, _, _ := procGetModuleHandleW.Call(0)
	className, _ := syscall.UTF16PtrFromString("ArkvidTrayWindowClass")
	winTitle, _ := syscall.UTF16PtrFromString("arkvid")

	taskbarStr, _ := syscall.UTF16PtrFromString("TaskbarCreated")
	rMsg, _, _ := procRegisterWindowMsgW.Call(uintptr(unsafe.Pointer(taskbarStr)))
	msgTaskbarCreated = uint32(rMsg)

	wc := wndClassExW{
		CbSize:        uint32(unsafe.Sizeof(wndClassExW{})),
		LpfnWndProc:   syscall.NewCallback(trayWndProc),
		HInstance:     hInst,
		LpszClassName: className,
	}
	_, _, _ = procRegisterClassExW.Call(uintptr(unsafe.Pointer(&wc)))

	hwnd, _, _ := procCreateWindowExW.Call(
		0,
		uintptr(unsafe.Pointer(className)),
		uintptr(unsafe.Pointer(winTitle)),
		0, 0, 0, 0, 0,
		0, 0, hInst, 0,
	)
	if hwnd == 0 {
		<-ctx.Done()
		return
	}

	hIcon := loadTrayIcon()
	defer func() {
		if hIcon != 0 {
			_, _, _ = procDestroyIcon.Call(hIcon)
		}
	}()

	nid := notifyIconDataW{
		CbSize:           uint32(unsafe.Sizeof(notifyIconDataW{})),
		HWnd:             hwnd,
		UID:              1,
		UFlags:           nifMessage | nifIcon | nifTip,
		UCallbackMessage: wmTrayIcon,
		HIcon:            hIcon,
	}
	if tip, err := syscall.UTF16FromString(opts.Tooltip); err == nil {
		copy(nid.SzTip[:], tip)
	}

	activeMu.Lock()
	activeNID = nid
	activeMu.Unlock()

	_, _, _ = procShellNotifyIconW.Call(nimAdd, uintptr(unsafe.Pointer(&nid)))
	defer procShellNotifyIconW.Call(nimDelete, uintptr(unsafe.Pointer(&nid)))

	// Close the tray window cleanly whenever ctx is cancelled (e.g. self-update restart or SIGINT).
	go func() {
		<-ctx.Done()
		_, _, _ = procPostMessageW.Call(hwnd, wmClose, 0, 0)
	}()

	var msg winMsg
	for {
		ret, _, _ := procGetMessageW.Call(uintptr(unsafe.Pointer(&msg)), 0, 0, 0)
		if int32(ret) <= 0 {
			break
		}
		_, _, _ = procTranslateMessage.Call(uintptr(unsafe.Pointer(&msg)))
		_, _, _ = procDispatchMessageW.Call(uintptr(unsafe.Pointer(&msg)))
	}
}

func loadTrayIcon() uintptr {
	if len(iconPNG) > 0 {
		h, _, _ := procCreateIconFromRes.Call(
			uintptr(unsafe.Pointer(&iconPNG[0])),
			uintptr(len(iconPNG)),
			1,          // TRUE = icon
			0x00030000, // Windows icon format version 3.0 (supports embedded PNG)
			32, 32,
			lrDefaultColor,
		)
		if h != 0 {
			return h
		}
	}
	h, _, _ := procLoadIconW.Call(0, idiApplication)
	return h
}

func showContextMenu(hwnd uintptr) {
	menu, _, _ := procCreatePopupMenu.Call()
	if menu == 0 {
		return
	}
	defer procDestroyMenu.Call(menu)

	sOpen, _ := syscall.UTF16PtrFromString("Web Arayüzünü Aç")
	sDir, _ := syscall.UTF16PtrFromString("Arşiv Klasörünü Aç")
	sQuit, _ := syscall.UTF16PtrFromString("Çıkış")

	_, _, _ = procAppendMenuW.Call(menu, mfString, cmdOpenWeb, uintptr(unsafe.Pointer(sOpen)))
	_, _, _ = procAppendMenuW.Call(menu, mfString, cmdOpenArchive, uintptr(unsafe.Pointer(sDir)))
	_, _, _ = procAppendMenuW.Call(menu, mfSeparator, 0, 0)
	_, _, _ = procAppendMenuW.Call(menu, mfString, cmdQuit, uintptr(unsafe.Pointer(sQuit)))

	var pt point
	_, _, _ = procGetCursorPos.Call(uintptr(unsafe.Pointer(&pt)))
	_, _, _ = procSetForegroundWnd.Call(hwnd)

	cmd, _, _ := procTrackPopupMenu.Call(
		menu,
		tpmRightAlign|tpmBottomAlign|tpmReturnCmd|tpmNonotify,
		uintptr(pt.X),
		uintptr(pt.Y),
		0,
		hwnd,
		0,
	)
	// MSDN requirement so clicking outside the popup menu dismisses it cleanly.
	_, _, _ = procPostMessageW.Call(hwnd, wmNull, 0, 0)

	activeMu.Lock()
	opts := activeOpts
	activeMu.Unlock()

	switch cmd {
	case cmdOpenWeb:
		if opts.WebURL != "" {
			OpenURL(opts.WebURL)
		}
	case cmdOpenArchive:
		if opts.ArchiveDir != "" {
			OpenFolder(opts.ArchiveDir)
		}
	case cmdQuit:
		if opts.OnQuit != nil {
			opts.OnQuit()
		}
		_, _, _ = procPostMessageW.Call(hwnd, wmClose, 0, 0)
	}
}

func trayWndProc(hwnd uintptr, msg uint32, wParam, lParam uintptr) uintptr {
	if msgTaskbarCreated != 0 && msg == msgTaskbarCreated {
		activeMu.Lock()
		nid := activeNID
		activeMu.Unlock()
		_, _, _ = procShellNotifyIconW.Call(nimAdd, uintptr(unsafe.Pointer(&nid)))
		return 0
	}

	switch msg {
	case wmTrayIcon:
		switch lParam {
		case wmLButtonUp, wmLButtonDbl, wmRButtonUp, wmContextMenu:
			showContextMenu(hwnd)
		}
		return 0

	case wmClose:
		_, _, _ = procDestroyWindow.Call(hwnd)
		return 0

	case wmDestroy:
		_, _, _ = procPostQuitMessage.Call(0)
		return 0
	}

	ret, _, _ := procDefWindowProcW.Call(hwnd, uintptr(msg), wParam, lParam)
	return ret
}
