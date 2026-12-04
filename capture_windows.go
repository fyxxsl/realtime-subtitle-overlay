//go:build windows

package main

import (
	"bytes"
	"encoding/base64"
	"fmt"
	"image"
	"image/jpeg"
	"log"
	"os"
	"sort"
	"strconv"
	"strings"
	"syscall"
	"unsafe"

	"golang.org/x/sys/windows"
)

var (
	user32 = windows.NewLazySystemDLL("user32.dll")
	gdi32  = windows.NewLazySystemDLL("gdi32.dll")
	dwmapi = windows.NewLazySystemDLL("dwmapi.dll")

	procSetProcessDpiAwarenessContext = user32.NewProc("SetProcessDpiAwarenessContext")
	procEnumWindows                   = user32.NewProc("EnumWindows")
	procIsWindow                      = user32.NewProc("IsWindow")
	procIsWindowVisible               = user32.NewProc("IsWindowVisible")
	procIsIconic                      = user32.NewProc("IsIconic")
	procGetWindowTextLengthW          = user32.NewProc("GetWindowTextLengthW")
	procGetWindowTextW                = user32.NewProc("GetWindowTextW")
	procGetClassNameW                 = user32.NewProc("GetClassNameW")
	procGetWindowThreadProcessId      = user32.NewProc("GetWindowThreadProcessId")
	procGetWindowRect                 = user32.NewProc("GetWindowRect")
	procGetWindowLongPtrW             = user32.NewProc("GetWindowLongPtrW")
	procSetWindowLongPtrW             = user32.NewProc("SetWindowLongPtrW")
	procSetWindowPos                  = user32.NewProc("SetWindowPos")
	procShowWindow                    = user32.NewProc("ShowWindow")
	procSetForegroundWindow           = user32.NewProc("SetForegroundWindow")
	procSetWindowDisplayAffinity      = user32.NewProc("SetWindowDisplayAffinity")
	procPrintWindow                   = user32.NewProc("PrintWindow")
	procGetDC                         = user32.NewProc("GetDC")
	procReleaseDC                     = user32.NewProc("ReleaseDC")

	procCreateCompatibleDC = gdi32.NewProc("CreateCompatibleDC")
	procDeleteDC           = gdi32.NewProc("DeleteDC")
	procCreateDIBSection   = gdi32.NewProc("CreateDIBSection")
	procSelectObject       = gdi32.NewProc("SelectObject")
	procDeleteObject       = gdi32.NewProc("DeleteObject")
	procBitBlt             = gdi32.NewProc("BitBlt")

	procDwmGetWindowAttribute = dwmapi.NewProc("DwmGetWindowAttribute")
)

const (
	dpiAwarenessContextPerMonitorAwareV2 = ^uintptr(3) // (DPI_AWARENESS_CONTEXT)-4

	gwlExStyle       = -20
	wsExLayered      = 0x00080000
	wsExTransparent  = 0x00000020
	wsExToolWindow   = 0x00000080
	wdaExcludeFromCapture = 0x00000011

	pwRenderFullContent = 0x00000002
	dibRGBColors        = 0
	biRGB               = 0
	srccopy             = 0x00CC0020
	captureBlt          = 0x40000000

	swpNoSize        = 0x0001
	swpNoActivate    = 0x0010
	swpNoZOrder      = 0x0004
	swpNoOwnerZOrder = 0x0200
	swpShowWindow    = 0x0040

	swRestore   = 9
	hwndTopMost = ^uintptr(0) // (HWND)-1

	dwmwaExtendedFrameBounds = 9
)

type winRect struct {
	Left   int32
	Top    int32
	Right  int32
	Bottom int32
}

type bitmapInfoHeader struct {
	BiSize          uint32
	BiWidth         int32
	BiHeight        int32
	BiPlanes        uint16
	BiBitCount      uint16
	BiCompression   uint32
	BiSizeImage     uint32
	BiXPelsPerMeter int32
	BiYPelsPerMeter int32
	BiClrUsed       uint32
	BiClrImportant  uint32
}

type bitmapInfo struct {
	BmiHeader bitmapInfoHeader
	BmiColors [1]uint32
}

// TargetWindow 表示可供锁定截图的目标游戏/应用窗口
type TargetWindow struct {
	HWND    string `json:"hwnd"`
	PID     uint32 `json:"pid"`
	Name    string `json:"name"`
	Title   string `json:"title"`
	Display string `json:"display"`
	Width   int    `json:"width"`
	Height  int    `json:"height"`
}

// ROI 表示相对于目标整窗画面的归一化区域 [0.0, 1.0]
type ROI struct {
	X float64 `json:"x"`
	Y float64 `json:"y"`
	W float64 `json:"w"`
	H float64 `json:"h"`
}

// CapturePreview 返回给前端的预览图数据
type CapturePreview struct {
	ImageDataURL string `json:"imageDataUrl"`
	Width        int    `json:"width"`
	Height       int    `json:"height"`
	CaptureMode  string `json:"captureMode"`
}

var ignoredShellProcesses = map[string]struct{}{
	"textinputhost.exe":           {},
	"searchhost.exe":              {},
	"shellexperiencehost.exe":     {},
	"startmenuexperiencehost.exe": {},
	"lockapp.exe":                 {},
	"systemsettings.exe":          {},
	"applicationframehost.exe":    {},
}

var ignoredExplorerClasses = map[string]struct{}{
	"progman":       {},
	"workerw":       {},
	"shell_traywnd": {},
}

// EnableDPIAwareness 开启 Per-Monitor V2 DPI 感知，保证高分屏下窗口坐标精确
func EnableDPIAwareness() {
	if procSetProcessDpiAwarenessContext.Find() == nil {
		_, _, _ = procSetProcessDpiAwarenessContext.Call(dpiAwarenessContextPerMonitorAwareV2)
	}
}

// ParseHWND 将十进制句柄字符串解析为 windows.HWND
func ParseHWND(hwndStr string) (windows.HWND, error) {
	hwndStr = strings.TrimSpace(hwndStr)
	if hwndStr == "" {
		return 0, fmt.Errorf("窗口句柄为空")
	}
	v, err := strconv.ParseUint(hwndStr, 10, 64)
	if err != nil || v == 0 {
		return 0, fmt.Errorf("无效的窗口句柄: %s", hwndStr)
	}
	return windows.HWND(uintptr(v)), nil
}

// IsWindowValid 检查句柄是否仍然存在
func IsWindowValid(hwnd windows.HWND) bool {
	if hwnd == 0 {
		return false
	}
	ret, _, _ := procIsWindow.Call(uintptr(hwnd))
	return ret != 0
}

// IsWindowMinimized 检查窗口是否处于最小化状态
func IsWindowMinimized(hwnd windows.HWND) bool {
	if hwnd == 0 {
		return false
	}
	ret, _, _ := procIsIconic.Call(uintptr(hwnd))
	return ret != 0
}

// GetWindowBounds 返回窗口在屏幕上的像素位置与尺寸
func GetWindowBounds(hwnd windows.HWND) (x, y, w, h int, ok bool) {
	if hwnd == 0 {
		return 0, 0, 0, 0, false
	}
	var r winRect
	ret, _, _ := procGetWindowRect.Call(uintptr(hwnd), uintptr(unsafe.Pointer(&r)))
	if ret == 0 {
		return 0, 0, 0, 0, false
	}
	w = int(r.Right - r.Left)
	h = int(r.Bottom - r.Top)
	if w <= 0 || h <= 0 {
		return 0, 0, 0, 0, false
	}
	return int(r.Left), int(r.Top), w, h, true
}

// GetWindowVisualBounds 返回窗口在屏幕上的 DWM 真实可视物理边界（自动去除隐形阴影并兼容 DPI Unaware 窗口），失败时回退 GetWindowBounds
func GetWindowVisualBounds(hwnd windows.HWND) (x, y, w, h int, ok bool) {
	if hwnd == 0 {
		return 0, 0, 0, 0, false
	}
	if procDwmGetWindowAttribute.Find() == nil {
		var r winRect
		hr, _, _ := procDwmGetWindowAttribute.Call(
			uintptr(hwnd),
			uintptr(dwmwaExtendedFrameBounds),
			uintptr(unsafe.Pointer(&r)),
			uintptr(unsafe.Sizeof(r)),
		)
		if hr == 0 {
			w = int(r.Right - r.Left)
			h = int(r.Bottom - r.Top)
			if w > 0 && h > 0 {
				return int(r.Left), int(r.Top), w, h, true
			}
		}
	}
	return GetWindowBounds(hwnd)
}

func getWindowLongPtr(hwnd windows.HWND, index int32) (uintptr, error) {
	proc := procGetWindowLongPtrW
	if proc.Find() != nil {
		proc = user32.NewProc("GetWindowLongW")
	}
	ret, _, err := proc.Call(uintptr(hwnd), uintptr(index))
	if ret == 0 && err != nil && err.Error() != "The operation completed successfully." {
		return 0, err
	}
	return ret, nil
}

func setWindowLongPtr(hwnd windows.HWND, index int32, val uintptr) error {
	proc := procSetWindowLongPtrW
	if proc.Find() != nil {
		proc = user32.NewProc("SetWindowLongW")
	}
	_, _, err := proc.Call(uintptr(hwnd), uintptr(index), val)
	if err != nil && err.Error() != "The operation completed successfully." {
		return err
	}
	return nil
}

// SetWindowPassthrough 设置或取消指定窗口的鼠标穿透样式
func SetWindowPassthrough(hwnd windows.HWND, enable bool) error {
	if hwnd == 0 {
		return fmt.Errorf("窗口句柄无效")
	}
	style, err := getWindowLongPtr(hwnd, gwlExStyle)
	if err != nil {
		return fmt.Errorf("获取窗口扩展样式失败: %w", err)
	}
	var newStyle uintptr
	if enable {
		newStyle = style | uintptr(wsExLayered) | uintptr(wsExTransparent)
	} else {
		newStyle = style &^ uintptr(wsExTransparent)
	}
	if err := setWindowLongPtr(hwnd, gwlExStyle, newStyle); err != nil {
		return fmt.Errorf("设置窗口扩展样式失败: %w", err)
	}
	return nil
}

// MoveWindowPos 仅移动窗口位置而不改变尺寸和焦点
func MoveWindowPos(hwnd windows.HWND, x, y int) {
	if hwnd == 0 {
		return
	}
	_, _, _ = procSetWindowPos.Call(
		uintptr(hwnd),
		0,
		uintptr(x),
		uintptr(y),
		0,
		0,
		uintptr(swpNoSize|swpNoZOrder|swpNoActivate|swpNoOwnerZOrder),
	)
}

// BringWindowToFront 若最小化则还原，并将窗口置前激活
func BringWindowToFront(hwnd windows.HWND) {
	if hwnd == 0 {
		return
	}
	if IsWindowMinimized(hwnd) {
		_, _, _ = procShowWindow.Call(uintptr(hwnd), uintptr(swRestore))
	}
	_, _, _ = procSetForegroundWindow.Call(uintptr(hwnd))
}

// SetWindowRectTopMost 精确将窗口以 TopMost 形态铺设到指定物理像素矩形
func SetWindowRectTopMost(hwnd windows.HWND, x, y, w, h int) {
	if hwnd == 0 || w <= 0 || h <= 0 {
		return
	}
	_, _, _ = procSetWindowPos.Call(
		uintptr(hwnd),
		hwndTopMost,
		uintptr(x),
		uintptr(y),
		uintptr(w),
		uintptr(h),
		uintptr(swpShowWindow),
	)
}

// ExcludeWindowFromCapture 使本程序悬浮窗在桌面捕获（BitBlt）中隐身，避免遮挡识别区域
func ExcludeWindowFromCapture(hwnd windows.HWND) error {
	if hwnd == 0 {
		return fmt.Errorf("窗口句柄无效")
	}
	if procSetWindowDisplayAffinity.Find() != nil {
		return fmt.Errorf("当前系统不支持 SetWindowDisplayAffinity")
	}
	ret, _, err := procSetWindowDisplayAffinity.Call(uintptr(hwnd), uintptr(wdaExcludeFromCapture))
	if ret == 0 {
		return fmt.Errorf("SetWindowDisplayAffinity 失败: %w", err)
	}
	return nil
}

// FindSelfWindow 查找当前进程的主窗口句柄
func FindSelfWindow(expectedTitle string) windows.HWND {
	selfPID := uint32(os.Getpid())
	var found windows.HWND
	var fallback windows.HWND

	cb := syscall.NewCallback(func(hwnd uintptr, lparam uintptr) uintptr {
		var pid uint32
		_, _, _ = procGetWindowThreadProcessId.Call(hwnd, uintptr(unsafe.Pointer(&pid)))
		if pid != selfPID {
			return 1
		}
		if fallback == 0 {
			fallback = windows.HWND(hwnd)
		}
		title := readWindowTitle(hwnd)
		if title == expectedTitle {
			found = windows.HWND(hwnd)
			return 0
		}
		return 1
	})
	_, _, _ = procEnumWindows.Call(cb, 0)
	if found != 0 {
		return found
	}
	return fallback
}

func readWindowTitle(hwnd uintptr) string {
	length, _, _ := procGetWindowTextLengthW.Call(hwnd)
	if length == 0 {
		return ""
	}
	buf := make([]uint16, length+1)
	readLen, _, _ := procGetWindowTextW.Call(hwnd, uintptr(unsafe.Pointer(&buf[0])), uintptr(length+1))
	if readLen == 0 {
		return ""
	}
	return strings.TrimSpace(windows.UTF16ToString(buf[:readLen]))
}

func readWindowClass(hwnd uintptr) string {
	buf := make([]uint16, 128)
	n, _, _ := procGetClassNameW.Call(hwnd, uintptr(unsafe.Pointer(&buf[0])), uintptr(len(buf)))
	if n == 0 {
		return ""
	}
	return strings.TrimSpace(windows.UTF16ToString(buf[:n]))
}

func buildProcessNameMap() map[uint32]string {
	pidToName := make(map[uint32]string)
	snap, err := windows.CreateToolhelp32Snapshot(windows.TH32CS_SNAPPROCESS, 0)
	if err != nil {
		return pidToName
	}
	defer windows.CloseHandle(snap)

	var entry windows.ProcessEntry32
	entry.Size = uint32(unsafe.Sizeof(entry))
	if err := windows.Process32First(snap, &entry); err == nil {
		for {
			pidToName[entry.ProcessID] = windows.UTF16ToString(entry.ExeFile[:])
			if err := windows.Process32Next(snap, &entry); err != nil {
				break
			}
		}
	}
	return pidToName
}

func truncateRunes(s string, maxLen int) string {
	runes := []rune(s)
	if len(runes) <= maxLen {
		return s
	}
	if maxLen <= 3 {
		return string(runes[:maxLen])
	}
	return string(runes[:maxLen-3]) + "..."
}

// ListTargetWindows 枚举当前系统中可供捕获的可见游戏/应用窗口
func ListTargetWindows() []TargetWindow {
	pidToName := buildProcessNameMap()
	selfPID := uint32(os.Getpid())
	results := make([]TargetWindow, 0, 24)

	cb := syscall.NewCallback(func(hwnd uintptr, lparam uintptr) uintptr {
		visible, _, _ := procIsWindowVisible.Call(hwnd)
		if visible == 0 {
			return 1
		}
		iconic, _, _ := procIsIconic.Call(hwnd)
		if iconic != 0 {
			return 1
		}

		var pid uint32
		_, _, _ = procGetWindowThreadProcessId.Call(hwnd, uintptr(unsafe.Pointer(&pid)))
		if pid == 0 || pid == selfPID {
			return 1
		}

		exStyle, err := getWindowLongPtr(windows.HWND(hwnd), gwlExStyle)
		if err == nil && (exStyle&wsExToolWindow) != 0 {
			return 1
		}

		title := readWindowTitle(hwnd)
		if title == "" {
			return 1
		}

		exeName := pidToName[pid]
		if exeName == "" {
			return 1
		}
		lowerName := strings.ToLower(exeName)
		if _, skip := ignoredShellProcesses[lowerName]; skip {
			return 1
		}
		if lowerName == "explorer.exe" {
			cls := strings.ToLower(readWindowClass(hwnd))
			if _, skipCls := ignoredExplorerClasses[cls]; skipCls {
				return 1
			}
		}

		_, _, w, h, ok := GetWindowVisualBounds(windows.HWND(hwnd))
		if !ok || w < 80 || h < 60 {
			return 1
		}

		hwndStr := strconv.FormatUint(uint64(hwnd), 10)
		results = append(results, TargetWindow{
			HWND:    hwndStr,
			PID:     pid,
			Name:    exeName,
			Title:   title,
			Display: fmt.Sprintf("%s [%s] (%dx%d)", truncateRunes(title, 36), exeName, w, h),
			Width:   w,
			Height:  h,
		})
		return 1
	})

	_, _, _ = procEnumWindows.Call(cb, 0)

	sort.Slice(results, func(i, j int) bool {
		ni := strings.ToLower(results[i].Name)
		nj := strings.ToLower(results[j].Name)
		if ni != nj {
			return ni < nj
		}
		return strings.ToLower(results[i].Title) < strings.ToLower(results[j].Title)
	})
	return results
}

// captureWithDIB 创建 32-bit Top-Down DIBSection 并安全释放所有 GDI 资源
func captureWithDIB(w, h int, drawFn func(memDC uintptr) error) (*image.RGBA, error) {
	if w <= 0 || h <= 0 {
		return nil, fmt.Errorf("无效截图尺寸: %dx%d", w, h)
	}

	screenDC, _, _ := procGetDC.Call(0)
	if screenDC == 0 {
		return nil, fmt.Errorf("获取桌面 DC 失败")
	}
	defer procReleaseDC.Call(0, screenDC)

	memDC, _, _ := procCreateCompatibleDC.Call(screenDC)
	if memDC == 0 {
		return nil, fmt.Errorf("创建兼容内存 DC 失败")
	}
	defer procDeleteDC.Call(memDC)

	var bmi bitmapInfo
	bmi.BmiHeader.BiSize = uint32(unsafe.Sizeof(bmi.BmiHeader))
	bmi.BmiHeader.BiWidth = int32(w)
	bmi.BmiHeader.BiHeight = -int32(h) // 负高度表示 Top-Down DIB，原点在左上角
	bmi.BmiHeader.BiPlanes = 1
	bmi.BmiHeader.BiBitCount = 32
	bmi.BmiHeader.BiCompression = biRGB

	var bits unsafe.Pointer
	hBitmap, _, _ := procCreateDIBSection.Call(
		memDC,
		uintptr(unsafe.Pointer(&bmi)),
		dibRGBColors,
		uintptr(unsafe.Pointer(&bits)),
		0,
		0,
	)
	if hBitmap == 0 || bits == nil {
		return nil, fmt.Errorf("创建 DIBSection 位图失败")
	}
	defer procDeleteObject.Call(hBitmap)

	oldObj, _, _ := procSelectObject.Call(memDC, hBitmap)
	if oldObj != 0 {
		defer procSelectObject.Call(memDC, oldObj)
	}

	if err := drawFn(memDC); err != nil {
		return nil, err
	}

	byteLen := w * h * 4
	raw := unsafe.Slice((*byte)(bits), byteLen)
	img := image.NewRGBA(image.Rect(0, 0, w, h))
	dst := img.Pix

	// DIB 格式为 BGRA，转换为 Go image.RGBA 的 RGBA，并将 Alpha 强制置 255
	for i := 0; i < byteLen; i += 4 {
		dst[i] = raw[i+2]
		dst[i+1] = raw[i+1]
		dst[i+2] = raw[i]
		dst[i+3] = 255
	}
	return img, nil
}

func captureByPrintWindow(hwnd windows.HWND, w, h int, flags uintptr) (*image.RGBA, error) {
	return captureWithDIB(w, h, func(memDC uintptr) error {
		ret, _, err := procPrintWindow.Call(uintptr(hwnd), memDC, flags)
		if ret == 0 {
			return fmt.Errorf("PrintWindow 调用失败 (flags=%d): %v", flags, err)
		}
		return nil
	})
}

func captureByDesktopBitBlt(x, y, w, h int) (*image.RGBA, error) {
	return captureWithDIB(w, h, func(memDC uintptr) error {
		screenDC, _, _ := procGetDC.Call(0)
		if screenDC == 0 {
			return fmt.Errorf("获取屏幕 DC 失败")
		}
		defer procReleaseDC.Call(0, screenDC)

		ret, _, err := procBitBlt.Call(
			memDC,
			0,
			0,
			uintptr(w),
			uintptr(h),
			screenDC,
			uintptr(x),
			uintptr(y),
			uintptr(srccopy|captureBlt),
		)
		if ret == 0 {
			return fmt.Errorf("BitBlt 屏幕区域捕获失败: %v", err)
		}
		return nil
	})
}

// isMostlyBlack 抽样检测截帧是否几乎全黑（常发生于部分硬件加速独占渲染表面）
func isMostlyBlack(img *image.RGBA) bool {
	if img == nil {
		return true
	}
	b := img.Bounds()
	w, h := b.Dx(), b.Dy()
	if w == 0 || h == 0 {
		return true
	}

	const grid = 18
	total := 0
	dark := 0
	for gy := 0; gy < grid; gy++ {
		py := b.Min.Y + (gy*h)/grid
		for gx := 0; gx < grid; gx++ {
			px := b.Min.X + (gx*w)/grid
			off := img.PixOffset(px, py)
			r, g, bl := img.Pix[off], img.Pix[off+1], img.Pix[off+2]
			total++
			if r <= 2 && g <= 2 && bl <= 2 {
				dark++
			}
		}
	}
	return total > 0 && dark*100 >= total*98
}

// CaptureWindowImage 捕获目标游戏窗口画面，返回图像及实际生效的捕获模式
func CaptureWindowImage(hwnd windows.HWND, mode string) (*image.RGBA, string, error) {
	if !IsWindowValid(hwnd) {
		return nil, "", fmt.Errorf("目标窗口已关闭或无效")
	}
	if IsWindowMinimized(hwnd) {
		return nil, "", fmt.Errorf("目标窗口处于最小化状态")
	}
	vx, vy, vw, vh, ok := GetWindowVisualBounds(hwnd)
	if !ok {
		return nil, "", fmt.Errorf("无法获取目标窗口尺寸")
	}

	mode = strings.ToLower(strings.TrimSpace(mode))
	if mode != "window" && mode != "desktop" {
		mode = "auto"
	}

	if mode == "desktop" {
		img, err := captureByDesktopBitBlt(vx, vy, vw, vh)
		return img, "desktop", err
	}

	if mode == "auto" {
		// 优先实时桌面 BitBlt（毫秒级抓取显示器真实画面，避免 DX 游戏 PrintWindow 冻帧）
		deskImg, deskErr := captureByDesktopBitBlt(vx, vy, vw, vh)
		if deskErr == nil && !isMostlyBlack(deskImg) {
			return deskImg, "desktop", nil
		}
		if deskErr != nil {
			log.Printf("Desktop BitBlt failed (%v), falling back to PrintWindow\n", deskErr)
		} else {
			log.Println("Desktop BitBlt returned black frame, falling back to PrintWindow")
		}
	}

	_, _, w, h, okRect := GetWindowBounds(hwnd)
	if !okRect {
		w, h = vw, vh
	}
	img, err := captureByPrintWindow(hwnd, w, h, pwRenderFullContent)
	if err == nil && !isMostlyBlack(img) {
		return img, "window", nil
	}

	// 部分老游戏窗口需要 flags=0 的 PrintWindow
	imgLegacy, errLegacy := captureByPrintWindow(hwnd, w, h, 0)
	if errLegacy == nil && !isMostlyBlack(imgLegacy) {
		return imgLegacy, "window", nil
	}
	if img != nil {
		return img, "window", nil
	}
	return nil, "window", err
}

// CaptureWindowROI 直接按归一化 ROI 捕获目标窗口局部区域（auto/desktop 模式仅截子矩形 <1ms 且防 DX 冻帧）
func CaptureWindowROI(hwnd windows.HWND, roi ROI, mode string) (*image.RGBA, string, error) {
	if !IsWindowValid(hwnd) {
		return nil, "", fmt.Errorf("目标窗口已关闭或无效")
	}
	if IsWindowMinimized(hwnd) {
		return nil, "", fmt.Errorf("目标窗口处于最小化状态")
	}

	mode = strings.ToLower(strings.TrimSpace(mode))
	if mode != "window" && mode != "desktop" {
		mode = "auto"
	}

	r := ClampROI(roi)
	if mode == "auto" || mode == "desktop" {
		vx, vy, vw, vh, ok := GetWindowVisualBounds(hwnd)
		if !ok {
			return nil, "", fmt.Errorf("无法获取目标窗口尺寸")
		}
		rx := vx + int(r.X*float64(vw))
		ry := vy + int(r.Y*float64(vh))
		rw := int(r.W * float64(vw))
		rh := int(r.H * float64(vh))
		if rw < 16 {
			rw = 16
		}
		if rh < 16 {
			rh = 16
		}
		if rx+rw > vx+vw {
			rx = vx + vw - rw
			if rx < vx {
				rx = vx
				rw = vw
			}
		}
		if ry+rh > vy+vh {
			ry = vy + vh - rh
			if ry < vy {
				ry = vy
				rh = vh
			}
		}

		subImg, err := captureByDesktopBitBlt(rx, ry, rw, rh)
		if mode == "desktop" {
			return subImg, "desktop", err
		}
		if err == nil && !isMostlyBlack(subImg) {
			return subImg, "desktop", nil
		}
	}

	fullImg, usedMode, err := CaptureWindowImage(hwnd, "window")
	if err != nil {
		return nil, usedMode, err
	}
	return CropROI(fullImg, r), usedMode, nil
}

// ClampROI 规范化并约束 ROI 至合法比例范围 [0.0, 1.0]
func ClampROI(roi ROI) ROI {
	if roi.W <= 0 || roi.H <= 0 {
		return ROI{X: 0, Y: 0, W: 1, H: 1}
	}
	x := clampFloat(roi.X, 0, 0.96)
	y := clampFloat(roi.Y, 0, 0.96)
	w := clampFloat(roi.W, 0.04, 1.0-x)
	h := clampFloat(roi.H, 0.04, 1.0-y)
	return ROI{X: x, Y: y, W: w, H: h}
}

func clampFloat(v, minV, maxV float64) float64 {
	if v < minV {
		return minV
	}
	if v > maxV {
		return maxV
	}
	return v
}

// CropROI 按归一化比例裁剪 ROI，保证安全边界且宽高至少 16px
func CropROI(src *image.RGBA, roi ROI) *image.RGBA {
	if src == nil {
		return nil
	}
	b := src.Bounds()
	sw, sh := b.Dx(), b.Dy()
	if sw <= 0 || sh <= 0 {
		return src
	}

	r := ClampROI(roi)
	x0 := b.Min.X + int(r.X*float64(sw))
	y0 := b.Min.Y + int(r.Y*float64(sh))
	cw := int(r.W * float64(sw))
	ch := int(r.H * float64(sh))

	if cw < 16 {
		cw = 16
	}
	if ch < 16 {
		ch = 16
	}
	if x0+cw > b.Max.X {
		x0 = b.Max.X - cw
		if x0 < b.Min.X {
			x0 = b.Min.X
			cw = sw
		}
	}
	if y0+ch > b.Max.Y {
		y0 = b.Max.Y - ch
		if y0 < b.Min.Y {
			y0 = b.Min.Y
			ch = sh
		}
	}

	dst := image.NewRGBA(image.Rect(0, 0, cw, ch))
	for row := 0; row < ch; row++ {
		srcOff := src.PixOffset(x0, y0+row)
		dstOff := row * dst.Stride
		copy(dst.Pix[dstOff:dstOff+cw*4], src.Pix[srcOff:srcOff+cw*4])
	}
	return dst
}

// EncodePreviewDataURL 将图像压缩为供前端画框预览使用的 JPEG DataURL
func EncodePreviewDataURL(img *image.RGBA, maxWidth int, quality int) (string, error) {
	if img == nil {
		return "", fmt.Errorf("预览图像为空")
	}
	scaled := ResizeImageMaxWidth(img, maxWidth)
	var buf bytes.Buffer
	if err := jpeg.Encode(&buf, scaled, &jpeg.Options{Quality: quality}); err != nil {
		return "", fmt.Errorf("编码预览 JPEG 失败: %w", err)
	}
	return "data:image/jpeg;base64," + base64.StdEncoding.EncodeToString(buf.Bytes()), nil
}
