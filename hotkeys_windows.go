//go:build windows

package main

import (
	"log"
	"runtime"
	"sync"
	"unsafe"

	"golang.org/x/sys/windows"
)

var (
	procRegisterHotKey     = user32.NewProc("RegisterHotKey")
	procUnregisterHotKey   = user32.NewProc("UnregisterHotKey")
	procGetMessageW        = user32.NewProc("GetMessageW")
	procPostThreadMessageW = user32.NewProc("PostThreadMessageW")
)

const (
	modAlt      = 0x0001
	modNoRepeat = 0x4000

	wmHotkey = 0x0312
	wmQuit   = 0x0012

	hotkeyIDPause       = 1 // Alt + Q
	hotkeyIDForce       = 2 // Alt + F
	hotkeyIDPassthrough = 3 // Alt + T
	hotkeyIDReselectROI = 4 // Alt + R
)

type winPoint struct {
	X int32
	Y int32
}

type winMsg struct {
	Hwnd    uintptr
	Message uint32
	WParam  uintptr
	LParam  uintptr
	Time    uint32
	Pt      winPoint
}

// HotkeyManager 管理全局快捷键生命周期
type HotkeyManager struct {
	mu       sync.Mutex
	running  bool
	threadID uint32
	doneCh   chan struct{}
}

// NewHotkeyManager 创建热键管理器
func NewHotkeyManager() *HotkeyManager {
	return &HotkeyManager{}
}

// Start 启动热键监听线程；重复调用时先忽略已运行状态
func (h *HotkeyManager) Start(onAction func(action string)) {
	h.mu.Lock()
	if h.running {
		h.mu.Unlock()
		return
	}
	h.running = true
	doneCh := make(chan struct{})
	h.doneCh = doneCh
	readyCh := make(chan uint32, 1)
	h.mu.Unlock()

	go func() {
		runtime.LockOSThread()
		defer runtime.UnlockOSThread()
		defer close(doneCh)

		tid := windows.GetCurrentThreadId()
		readyCh <- tid

		bindings := []struct {
			id     uintptr
			vk     uintptr
			label  string
			action string
		}{
			{hotkeyIDPause, 'Q', "Alt+Q", "pause"},
			{hotkeyIDForce, 'F', "Alt+F", "force"},
			{hotkeyIDPassthrough, 'T', "Alt+T", "passthrough"},
			{hotkeyIDReselectROI, 'R', "Alt+R", "reselect_roi"},
		}

		registered := make([]uintptr, 0, len(bindings))
		actionByID := make(map[uintptr]string, len(bindings))
		for _, b := range bindings {
			ret, _, err := procRegisterHotKey.Call(0, b.id, uintptr(modAlt|modNoRepeat), b.vk)
			if ret == 0 {
				log.Printf("Warning: failed to register hotkey %s: %v\n", b.label, err)
				continue
			}
			registered = append(registered, b.id)
			actionByID[b.id] = b.action
		}

		defer func() {
			for _, id := range registered {
				_, _, _ = procUnregisterHotKey.Call(0, id)
			}
		}()

		var msg winMsg
		for {
			ret, _, _ := procGetMessageW.Call(uintptr(unsafe.Pointer(&msg)), 0, 0, 0)
			// GetMessageW 返回 0 表示 WM_QUIT，-1 表示出错
			if int32(ret) <= 0 {
				break
			}
			if msg.Message == wmHotkey {
				if action, ok := actionByID[msg.WParam]; ok && onAction != nil {
					onAction(action)
				}
			}
		}
	}()

	tid := <-readyCh
	h.mu.Lock()
	h.threadID = tid
	h.mu.Unlock()
}

// Stop 发送 WM_QUIT 停止热键线程并等待注销完成
func (h *HotkeyManager) Stop() {
	h.mu.Lock()
	if !h.running {
		h.mu.Unlock()
		return
	}
	tid := h.threadID
	doneCh := h.doneCh
	h.running = false
	h.threadID = 0
	h.doneCh = nil
	h.mu.Unlock()

	if tid != 0 {
		_, _, _ = procPostThreadMessageW.Call(uintptr(tid), uintptr(wmQuit), 0, 0)
	}
	if doneCh != nil {
		<-doneCh
	}
}
