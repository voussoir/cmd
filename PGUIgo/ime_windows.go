package main

import "syscall"

const (
	wm_ime_composition      = 0x010F
	wm_ime_endcomposition   = 0x010E
	wm_ime_startcomposition = 0x010D
	gcs_resultstr           = 0x0800
)

var (
	user32               = syscall.NewLazyDLL("user32.dll")
	set_window_long_ptr  = user32.NewProc("SetWindowLongPtrW")
	call_window_proc     = user32.NewProc("CallWindowProcW")
	def_window_proc      = user32.NewProc("DefWindowProcW")
	ime_end_pending      bool
	ime_subclass_hwnd    uintptr
	old_wndproc          uintptr
	ime_wndproc_callback = syscall.NewCallback(ime_wndproc)
)

// install_ime_subclass works around an ordering issue between Windows and
// Gio's IME handling. Windows sends WM_IME_ENDCOMPOSITION before the final
// WM_IME_COMPOSITION carrying GCS_RESULTSTR. Gio clears its composing range on
// the end message, so the committed text is inserted at the caret instead of
// replacing the preedit, duplicating the last syllable.
//
// Holding the end message until the result arrives keeps Gio's composing range
// alive long enough to replace the preedit correctly.
func install_ime_subclass(hwnd uintptr) {
	if hwnd == 0 || hwnd == ime_subclass_hwnd {
		return
	}

	ime_subclass_hwnd = hwnd
	ime_end_pending = false
	old, _, _ := set_window_long_ptr.Call(hwnd, ^uintptr(3), ime_wndproc_callback)
	old_wndproc = old
}

func call_old_wndproc(hwnd, msg, wparam, lparam uintptr) uintptr {
	if old_wndproc == 0 {
		result, _, _ := def_window_proc.Call(hwnd, msg, wparam, lparam)
		return result
	}

	result, _, _ := call_window_proc.Call(old_wndproc, hwnd, msg, wparam, lparam)
	return result
}

func ime_wndproc(hwnd, msg, wparam, lparam, id, ref uintptr) uintptr {
	switch {
	case msg == wm_ime_endcomposition:
		ime_end_pending = true
		return 0

	case msg == wm_ime_startcomposition:
		if ime_end_pending {
			ime_end_pending = false
			call_old_wndproc(hwnd, wm_ime_endcomposition, 0, 0)
		}
		return call_old_wndproc(hwnd, msg, wparam, lparam)

	case msg == wm_ime_composition && lparam&gcs_resultstr != 0:
		ime_end_pending = false
		return call_old_wndproc(hwnd, msg, wparam, lparam)

	default:
		return call_old_wndproc(hwnd, msg, wparam, lparam)
	}
}
