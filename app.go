//go:build windows

package main

import (
	"context"
	"fmt"
	"log"
	"os"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	wailsRuntime "github.com/wailsapp/wails/v2/pkg/runtime"
	"golang.org/x/sys/windows"
)

const appWindowTitle = "Game Subtitle Overlay"

// EngineConfig 启动视觉翻译引擎所需的全部配置
type EngineConfig struct {
	APIKey         string `json:"apiKey"`
	Model          string `json:"model"`
	TargetHWND     string `json:"targetHwnd"`
	TargetTitle    string `json:"targetTitle"`
	CaptureMode    string `json:"captureMode"`    // auto | window | desktop
	SceneMode      string `json:"sceneMode"`      // dialog | action3a
	ROI            ROI    `json:"roi"`            // 归一化裁剪框
	SourceLang     string `json:"sourceLang"`     // auto | 日语 | 英语 ...
	TargetLang     string `json:"targetLang"`     // 简体中文 | 繁体中文 | English ...
	Bilingual      bool   `json:"bilingual"`
	FastNoThinking bool   `json:"fastNoThinking"`
	FollowWindow   bool   `json:"followWindow"`
	ProxyURL       string `json:"proxyUrl"`
	Glossary       string `json:"glossary"`
}

// App Wails 应用主控制器
type App struct {
	ctx context.Context

	mu        sync.Mutex
	sessionID uint64
	cancel    context.CancelFunc

	cfgMu      sync.RWMutex
	activeROI  ROI
	paused     atomic.Bool
	inPicker   atomic.Bool
	forceCh    chan struct{}
	resetDetCh chan struct{}

	styleMu        sync.Mutex
	selfHWND       windows.HWND
	isPassthrough  bool
	lastMode       string
	overlayW       int
	overlayH       int
	savedPickerX   int
	savedPickerY   int
	savedPickerW   int
	savedPickerH   int
	savedHasBounds bool
	savedLogW      int
	savedLogH      int

	visionClient *GeminiVisionClient
	cache        *TranslationCache
	hotkeys      *HotkeyManager
	reqSeq       atomic.Uint64
}

// NewApp 创建应用实例
func NewApp() *App {
	return &App{
		visionClient: NewGeminiVisionClient(),
		cache:        NewTranslationCache(200),
		hotkeys:      NewHotkeyManager(),
		overlayW:     760,
		overlayH:     240,
		lastMode:     "setup",
	}
}

func (a *App) startup(ctx context.Context) {
	a.ctx = ctx
	go func() {
		// 等待窗口创建完成后开启防自截屏（WDA_EXCLUDEFROMCAPTURE）
		for i := 0; i < 10; i++ {
			hwnd := a.getSelfHWND()
			if hwnd != 0 {
				if err := ExcludeWindowFromCapture(hwnd); err != nil {
					log.Printf("ExcludeWindowFromCapture notice: %v\n", err)
				}
				return
			}
			time.Sleep(150 * time.Millisecond)
		}
	}()
}

func (a *App) shutdown(ctx context.Context) {
	_ = a.StopEngine()
}

func (a *App) getSelfHWND() windows.HWND {
	a.styleMu.Lock()
	defer a.styleMu.Unlock()
	if a.selfHWND != 0 && IsWindowValid(a.selfHWND) {
		return a.selfHWND
	}
	hwnd := FindSelfWindow(appWindowTitle)
	if hwnd != 0 {
		a.selfHWND = hwnd
	}
	return a.selfHWND
}

func (a *App) emitEvent(name string, data interface{}) {
	if a.ctx != nil {
		wailsRuntime.EventsEmit(a.ctx, name, data)
	}
}

// GetPresetModels 返回来自 model.txt 的预设视觉模型列表
func (a *App) GetPresetModels() []ModelOption {
	return PresetVisionModels()
}

// GetTargetWindows 枚举当前可见的游戏/应用窗口
func (a *App) GetTargetWindows() []TargetWindow {
	return ListTargetWindows()
}

// CaptureTargetPreview 抓取目标窗口当前画面供前端画框选 ROI
func (a *App) CaptureTargetPreview(hwndStr string, captureMode string) (*CapturePreview, error) {
	hwnd, err := ParseHWND(hwndStr)
	if err != nil {
		return nil, err
	}
	img, usedMode, err := CaptureWindowImage(hwnd, captureMode)
	if err != nil {
		return nil, err
	}
	dataURL, err := EncodePreviewDataURL(img, 1080, 78)
	if err != nil {
		return nil, err
	}
	b := img.Bounds()
	return &CapturePreview{
		ImageDataURL: dataURL,
		Width:        b.Dx(),
		Height:       b.Dy(),
		CaptureMode:  usedMode,
	}, nil
}

// CaptureROIPreview 按当前 ROI 裁剪目标窗口画面，返回高清局部预览图以校验框选准确性
func (a *App) CaptureROIPreview(hwndStr string, captureMode string, roi ROI) (*CapturePreview, error) {
	hwnd, err := ParseHWND(hwndStr)
	if err != nil {
		return nil, err
	}
	cropped, usedMode, err := CaptureWindowROI(hwnd, roi, captureMode)
	if err != nil {
		return nil, err
	}
	dataURL, err := EncodePreviewDataURL(cropped, 960, 88)
	if err != nil {
		return nil, err
	}
	b := cropped.Bounds()
	return &CapturePreview{
		ImageDataURL: dataURL,
		Width:        b.Dx(),
		Height:       b.Dy(),
		CaptureMode:  usedMode,
	}, nil
}

// EnterScreenPicker 将本程序透明窗口 1:1 铺设在目标游戏窗口正上方，用于直接透视拉框
func (a *App) EnterScreenPicker(hwndStr string) error {
	targetHWND, err := ParseHWND(hwndStr)
	if err != nil {
		return err
	}
	if !IsWindowValid(targetHWND) {
		return fmt.Errorf("目标游戏窗口已关闭，请刷新窗口列表")
	}

	_ = a.DisableMousePassthrough()

	// 先唤起目标游戏窗口以获取准确位置并使其显示在屏幕上
	BringWindowToFront(targetHWND)
	tx, ty, tw, th, ok := GetWindowVisualBounds(targetHWND)
	if !ok {
		return fmt.Errorf("无法获取目标游戏窗口坐标与尺寸")
	}

	selfHWND := a.getSelfHWND()
	if selfHWND == 0 {
		return fmt.Errorf("未找到悬浮窗自身句柄")
	}

	sx, sy, sw, sh, sok := GetWindowBounds(selfHWND)
	logW, logH := 0, 0
	if a.ctx != nil {
		logW, logH = wailsRuntime.WindowGetSize(a.ctx)
	}

	a.styleMu.Lock()
	a.savedPickerX = sx
	a.savedPickerY = sy
	a.savedPickerW = sw
	a.savedPickerH = sh
	a.savedHasBounds = sok
	a.savedLogW = logW
	a.savedLogH = logH
	a.styleMu.Unlock()

	a.inPicker.Store(true)
	// 两阶段跨屏防回弹铺设：首次 SetWindowPos 可能因跨屏触发 Wails WM_DPICHANGED 而按旧尺寸缩回，等待后重新校准
	SetWindowRectTopMost(selfHWND, tx, ty, tw, th)
	time.Sleep(80 * time.Millisecond)

	if tx2, ty2, tw2, th2, ok2 := GetWindowVisualBounds(targetHWND); ok2 {
		tx, ty, tw, th = tx2, ty2, tw2, th2
	}
	SetWindowRectTopMost(selfHWND, tx, ty, tw, th)
	time.Sleep(30 * time.Millisecond)

	if _, _, curW, curH, okSelf := GetWindowBounds(selfHWND); okSelf {
		dw := curW - tw
		dh := curH - th
		if dw < -4 || dw > 4 || dh < -4 || dh > 4 {
			SetWindowRectTopMost(selfHWND, tx, ty, tw, th)
		}
	}
	BringWindowToFront(selfHWND)
	return nil
}

// ExitScreenPicker 退出 1:1 透明框选并恢复为指定视图模式（setup 或 overlay）
func (a *App) ExitScreenPicker(targetMode string) {
	a.inPicker.Store(false)

	selfHWND := a.getSelfHWND()
	a.styleMu.Lock()
	hasSaved := a.savedHasBounds
	sx, sy, sw, sh := a.savedPickerX, a.savedPickerY, a.savedPickerW, a.savedPickerH
	logW, logH := a.savedLogW, a.savedLogH
	a.savedHasBounds = false
	a.styleMu.Unlock()

	if selfHWND != 0 && hasSaved && sw > 0 && sh > 0 {
		SetWindowRectTopMost(selfHWND, sx, sy, sw, sh)
	}
	if a.ctx != nil {
		if targetMode == "overlay" && logW >= 360 && logH >= 110 {
			wailsRuntime.WindowSetSize(a.ctx, logW, logH)
		} else {
			a.SetWindowMode(targetMode)
		}
		if selfHWND != 0 && hasSaved {
			MoveWindowPos(selfHWND, sx, sy)
		}
	}
}

// SetWindowMode 在 setup / overlay / roi 三种窗口形态间切换
func (a *App) SetWindowMode(mode string) {
	if a.ctx == nil {
		return
	}

	a.styleMu.Lock()
	if a.lastMode == "overlay" {
		if w, h := wailsRuntime.WindowGetSize(a.ctx); w >= 360 && h >= 110 {
			a.overlayW = w
			a.overlayH = h
		}
	}
	ovW, ovH := a.overlayW, a.overlayH
	a.lastMode = mode
	a.styleMu.Unlock()

	switch mode {
	case "setup":
		wailsRuntime.WindowSetSize(a.ctx, 540, 680)
	case "roi":
		wailsRuntime.WindowSetSize(a.ctx, 840, 560)
	case "overlay":
		if ovW < 360 {
			ovW = 760
		}
		if ovH < 110 {
			ovH = 240
		}
		wailsRuntime.WindowSetSize(a.ctx, ovW, ovH)
	}
}

// EnableMousePassthrough 开启悬浮窗鼠标穿透（锁定防误触）
func (a *App) EnableMousePassthrough() error {
	a.styleMu.Lock()
	defer a.styleMu.Unlock()

	if a.isPassthrough {
		return nil
	}
	hwnd := FindSelfWindow(appWindowTitle)
	if hwnd != 0 {
		a.selfHWND = hwnd
	} else {
		hwnd = a.selfHWND
	}
	if err := SetWindowPassthrough(hwnd, true); err != nil {
		return err
	}
	a.isPassthrough = true
	a.emitEvent("passthrough_changed", true)
	return nil
}

// DisableMousePassthrough 关闭悬浮窗鼠标穿透（恢复自由拖拽）
func (a *App) DisableMousePassthrough() error {
	a.styleMu.Lock()
	defer a.styleMu.Unlock()

	if !a.isPassthrough {
		return nil
	}
	hwnd := a.selfHWND
	if hwnd == 0 {
		hwnd = FindSelfWindow(appWindowTitle)
		a.selfHWND = hwnd
	}
	if err := SetWindowPassthrough(hwnd, false); err != nil {
		return err
	}
	a.isPassthrough = false
	a.emitEvent("passthrough_changed", false)
	return nil
}

// ToggleMousePassthrough 切换鼠标穿透并返回当前是否处于穿透状态
func (a *App) ToggleMousePassthrough() (bool, error) {
	a.styleMu.Lock()
	cur := a.isPassthrough
	a.styleMu.Unlock()

	if cur {
		err := a.DisableMousePassthrough()
		return false, err
	}
	err := a.EnableMousePassthrough()
	return true, err
}

// TogglePause 暂停或恢复自动画面识别
func (a *App) TogglePause() bool {
	newVal := !a.paused.Load()
	a.paused.Store(newVal)
	a.emitEvent("engine_paused", newVal)
	if newVal {
		a.emitEvent("engine_status", "已暂停自动识别（按 Alt+Q 恢复）")
	} else {
		a.signalResetDetector()
		a.emitEvent("engine_status", "已恢复监听画面字幕...")
	}
	return newVal
}

// TriggerManualCapture 立即抓取当前画面并强制翻译一次
func (a *App) TriggerManualCapture() error {
	a.mu.Lock()
	ch := a.forceCh
	running := a.cancel != nil
	a.mu.Unlock()

	if !running || ch == nil {
		return fmt.Errorf("翻译引擎尚未启动")
	}
	select {
	case ch <- struct{}{}:
	default:
	}
	return nil
}

// UpdateROI 运行时更新识别区域并重置变化检测器
func (a *App) UpdateROI(roi ROI) {
	clamped := ClampROI(roi)
	a.cfgMu.Lock()
	a.activeROI = clamped
	a.cfgMu.Unlock()
	a.signalResetDetector()
	a.emitEvent("engine_status", "字幕识别区域已更新")
}

func (a *App) signalResetDetector() {
	a.mu.Lock()
	ch := a.resetDetCh
	a.mu.Unlock()
	if ch != nil {
		select {
		case ch <- struct{}{}:
		default:
		}
	}
}

func (a *App) getActiveROI() ROI {
	a.cfgMu.RLock()
	defer a.cfgMu.RUnlock()
	return a.activeROI
}

// StartEngine 启动游戏视觉翻译会话
func (a *App) StartEngine(cfg EngineConfig) error {
	cfg.APIKey = strings.TrimSpace(cfg.APIKey)
	if cfg.APIKey == "" {
		cfg.APIKey = strings.TrimSpace(os.Getenv("GEMINI_API_KEY"))
	}
	if cfg.APIKey == "" {
		return fmt.Errorf("请先输入 Gemini API Key")
	}

	targetHWND, err := ParseHWND(cfg.TargetHWND)
	if err != nil {
		return err
	}
	if !IsWindowValid(targetHWND) {
		return fmt.Errorf("目标游戏窗口已关闭，请刷新窗口列表重新选择")
	}

	cfg.Model = normalizeModelName(cfg.Model)
	if cfg.TargetLang == "" {
		cfg.TargetLang = "简体中文"
	}
	if cfg.SourceLang == "" {
		cfg.SourceLang = "auto"
	}
	if cfg.SceneMode != SceneModeAction3A && cfg.SceneMode != SceneModeChat {
		cfg.SceneMode = SceneModeDialog
	}
	cfg.ROI = ClampROI(cfg.ROI)

	a.mu.Lock()
	if a.cancel != nil {
		a.cancel()
		a.cancel = nil
	}
	a.sessionID++
	sid := a.sessionID
	ctx, cancel := context.WithCancel(context.Background())
	a.cancel = cancel
	forceCh := make(chan struct{}, 1)
	resetDetCh := make(chan struct{}, 1)
	a.forceCh = forceCh
	a.resetDetCh = resetDetCh
	a.mu.Unlock()

	a.cfgMu.Lock()
	a.activeROI = cfg.ROI
	a.cfgMu.Unlock()
	a.paused.Store(false)

	if hwnd := a.getSelfHWND(); hwnd != 0 {
		_ = ExcludeWindowFromCapture(hwnd)
	}

	a.hotkeys.Start(func(action string) {
		a.handleHotkey(action)
	})

	go a.runSession(ctx, sid, targetHWND, cfg, forceCh, resetDetCh)
	if cfg.FollowWindow {
		go a.runWindowTracker(ctx, targetHWND)
	}
	return nil
}

func (a *App) handleHotkey(action string) {
	switch action {
	case "pause":
		a.TogglePause()
	case "force":
		_ = a.TriggerManualCapture()
	case "passthrough":
		if _, err := a.ToggleMousePassthrough(); err != nil {
			log.Printf("ToggleMousePassthrough hotkey error: %v\n", err)
		}
	case "reselect_roi":
		_ = a.DisableMousePassthrough()
		a.emitEvent("hotkey_reselect_roi", true)
	}
}

// StopEngine 停止翻译会话并恢复窗口正常交互状态
func (a *App) StopEngine() error {
	a.hotkeys.Stop()
	a.inPicker.Store(false)

	a.mu.Lock()
	if a.cancel != nil {
		a.cancel()
		a.cancel = nil
	}
	a.forceCh = nil
	a.resetDetCh = nil
	a.mu.Unlock()

	a.paused.Store(false)
	_ = a.DisableMousePassthrough()
	if a.ctx != nil {
		wailsRuntime.WindowShow(a.ctx)
	}
	return nil
}

func (a *App) runWindowTracker(ctx context.Context, targetHWND windows.HWND) {
	ticker := time.NewTicker(250 * time.Millisecond)
	defer ticker.Stop()

	selfHWND := a.getSelfHWND()
	lastTargetX, lastTargetY, _, _, hasLastTarget := GetWindowVisualBounds(targetHWND)
	lastSelfX, lastSelfY, _, _, hasLastSelf := GetWindowBounds(selfHWND)
	offsetX, offsetY := 0, 0
	hasOffset := hasLastTarget && hasLastSelf
	if hasOffset {
		offsetX = lastSelfX - lastTargetX
		offsetY = lastSelfY - lastTargetY
	}
	hiddenByMin := false

	for {
		select {
		case <-ctx.Done():
			if hiddenByMin && a.ctx != nil {
				wailsRuntime.WindowShow(a.ctx)
			}
			return
		case <-ticker.C:
			if a.inPicker.Load() {
				continue
			}
			if !IsWindowValid(targetHWND) {
				continue
			}
			if IsWindowMinimized(targetHWND) {
				if !hiddenByMin && a.ctx != nil {
					wailsRuntime.WindowHide(a.ctx)
					hiddenByMin = true
				}
				continue
			}
			if hiddenByMin && a.ctx != nil {
				wailsRuntime.WindowShow(a.ctx)
				hiddenByMin = false
			}

			tx, ty, _, _, tok := GetWindowVisualBounds(targetHWND)
			if !tok {
				continue
			}
			if selfHWND == 0 {
				selfHWND = a.getSelfHWND()
			}
			sx, sy, _, _, sok := GetWindowBounds(selfHWND)
			if !sok {
				continue
			}

			if !hasOffset {
				offsetX = sx - tx
				offsetY = sy - ty
				lastTargetX, lastTargetY = tx, ty
				lastSelfX, lastSelfY = sx, sy
				hasOffset = true
				continue
			}

			// 如果用户手动拖动了悬浮窗，更新相对偏移量
			if sx != lastSelfX || sy != lastSelfY {
				offsetX = sx - lastTargetX
				offsetY = sy - lastTargetY
				lastSelfX, lastSelfY = sx, sy
			}

			// 目标游戏窗口移动时，同步移动悬浮窗
			if tx != lastTargetX || ty != lastTargetY {
				newSX := tx + offsetX
				newSY := ty + offsetY
				MoveWindowPos(selfHWND, newSX, newSY)
				lastTargetX, lastTargetY = tx, ty
				lastSelfX, lastSelfY = newSX, newSY
			}
		}
	}
}

func (a *App) runSession(
	ctx context.Context,
	sessionID uint64,
	targetHWND windows.HWND,
	cfg EngineConfig,
	forceCh <-chan struct{},
	resetDetCh <-chan struct{},
) {
	defer func() {
		a.mu.Lock()
		if a.sessionID == sessionID && a.cancel != nil {
			a.cancel = nil
		}
		a.mu.Unlock()
	}()

	detCfg := DefaultDetectorConfig(cfg.SceneMode)
	detector := NewChangeDetector(detCfg)
	ticker := time.NewTicker(detCfg.PollInterval)
	defer ticker.Stop()

	cacheScope := fmt.Sprintf("%s|%s|%t|%s", cfg.SourceLang, cfg.TargetLang, cfg.Bilingual, strings.TrimSpace(cfg.Glossary))

	type pendingCapture struct {
		jpegBytes []byte
		dhash     uint64
		force     bool
	}

	type translationOutcome struct {
		reqID     uint64
		res       TranslateResult
		dhash     uint64
		latencyMs int64
		err       error
	}

	var (
		activeReqCancel context.CancelFunc
		activeReqDone   <-chan struct{}
		inFlight        bool
		pendingFrame    *pendingCapture
		history         []DialogueTurn
		lastSource      string
		lastTarget      string
		windowLostNotif bool
	)

	cancelActiveRequest := func() {
		if activeReqCancel != nil {
			activeReqCancel()
			if activeReqDone != nil {
				select {
				case <-activeReqDone:
				case <-time.After(150 * time.Millisecond):
				}
			}
			activeReqCancel = nil
			activeReqDone = nil
		}
		inFlight = false
	}
	defer cancelActiveRequest()

	outcomeCh := make(chan translationOutcome, 8)

	a.emitEvent("engine_status", fmt.Sprintf("正在监听 [%s] · 模型 %s", cfg.TargetTitle, cfg.Model))

	launchTranslation := func(jpegBytes []byte, dhash uint64, force bool) {
		reqCtx, reqCancel := context.WithCancel(ctx)
		doneCh := make(chan struct{})
		activeReqCancel = reqCancel
		activeReqDone = doneCh
		inFlight = true

		reqID := a.reqSeq.Add(1)
		a.emitEvent("subtitle_start", map[string]interface{}{"requestId": reqID})

		histSnapshot := append([]DialogueTurn(nil), history...)
		ls, lt := lastSource, lastTarget
		if force || cfg.SceneMode == SceneModeChat {
			// 手动强制识别或滚动聊天框模式时不使用上一句自动 SAME 跳过
			ls, lt = "", ""
		}

		go func() {
			defer close(doneCh)
			startAt := time.Now()
			res, err := a.visionClient.StreamTranslate(
				reqCtx,
				TranslateRequest{
					APIKey:         cfg.APIKey,
					Model:          cfg.Model,
					ProxyURL:       cfg.ProxyURL,
					SceneMode:      cfg.SceneMode,
					ImageJPEG:      jpegBytes,
					SourceLang:     cfg.SourceLang,
					TargetLang:     cfg.TargetLang,
					Bilingual:      cfg.Bilingual,
					FastNoThinking: cfg.FastNoThinking,
					Glossary:       cfg.Glossary,
					LastSource:     ls,
					LastTarget:     lt,
					History:        histSnapshot,
				},
				func(delta string) {
					if reqCtx.Err() == nil {
						a.emitEvent("subtitle_target_delta", map[string]interface{}{
							"requestId": reqID,
							"delta":     delta,
						})
					}
				},
				func(delta string) {
					if reqCtx.Err() == nil {
						a.emitEvent("subtitle_source_delta", map[string]interface{}{
							"requestId": reqID,
							"delta":     delta,
						})
					}
				},
			)
			if reqCtx.Err() != nil {
				return
			}
			outcomeCh <- translationOutcome{
				reqID:     reqID,
				res:       res,
				dhash:     dhash,
				latencyMs: time.Since(startAt).Milliseconds(),
				err:       err,
			}
		}()
	}

	processFrame := func(force bool) {
		if !IsWindowValid(targetHWND) {
			if !windowLostNotif {
				windowLostNotif = true
				a.emitEvent("engine_error", "目标游戏窗口已关闭，请停止并重新选择窗口")
			}
			return
		}
		windowLostNotif = false

		if IsWindowMinimized(targetHWND) {
			return
		}

		roiImg, _, err := CaptureWindowROI(targetHWND, a.getActiveROI(), cfg.CaptureMode)
		if err != nil {
			log.Printf("CaptureWindowROI error: %v\n", err)
			return
		}
		if roiImg == nil {
			return
		}

		now := time.Now()
		if !force {
			shouldTrigger, _ := detector.Feed(roiImg, now)
			if !shouldTrigger {
				return
			}
		}

		dhash := ComputeDHash(roiImg)
		if !force && cfg.SceneMode == SceneModeDialog {
			if cached, ok := a.cache.FindByDHash(cacheScope, dhash, 2); ok {
				if cached.Target == lastTarget && cached.Source == lastSource {
					return
				}
				reqID := a.reqSeq.Add(1)
				a.emitEvent("subtitle_start", map[string]interface{}{"requestId": reqID})
				if cached.Target != "" {
					a.emitEvent("subtitle_target_delta", map[string]interface{}{"requestId": reqID, "delta": cached.Target})
				}
				if cfg.Bilingual && cached.Source != "" {
					a.emitEvent("subtitle_source_delta", map[string]interface{}{"requestId": reqID, "delta": cached.Source})
				}
				a.emitEvent("subtitle_done", map[string]interface{}{
					"requestId": reqID,
					"source":    cached.Source,
					"target":    cached.Target,
					"status":    "ok",
					"latencyMs": 0,
					"cached":    true,
				})
				lastSource = cached.Source
				lastTarget = cached.Target
				history = appendHistory(history, cached.Source, cached.Target)
				return
			}
		}

		jpegBytes, err := EncodeJPEGForVLM(roiImg, 960, 82)
		if err != nil {
			log.Printf("EncodeJPEGForVLM error: %v\n", err)
			return
		}

		if force {
			// 手动触发时抢占取消旧请求并清空排队帧
			pendingFrame = nil
			cancelActiveRequest()
			launchTranslation(jpegBytes, dhash, true)
			return
		}

		if inFlight {
			// Single-Flight + Latest-Pending：有请求正在飞时只更新最新待发帧，不杀请求防活锁
			pendingFrame = &pendingCapture{
				jpegBytes: jpegBytes,
				dhash:     dhash,
				force:     false,
			}
			return
		}

		launchTranslation(jpegBytes, dhash, false)
	}

	for {
		select {
		case <-ctx.Done():
			return

		case <-resetDetCh:
			detector.Reset()
			pendingFrame = nil

		case <-forceCh:
			processFrame(true)

		case <-ticker.C:
			if a.paused.Load() || a.inPicker.Load() {
				continue
			}
			processFrame(false)

		case out := <-outcomeCh:
			inFlight = false
			activeReqCancel = nil
			activeReqDone = nil

			if out.err != nil {
				log.Printf("Translation error (req=%d): %v\n", out.reqID, out.err)
				a.emitEvent("subtitle_done", map[string]interface{}{
					"requestId": out.reqID,
					"status":    "error",
					"error":     out.err.Error(),
					"latencyMs": out.latencyMs,
				})
				a.emitEvent("engine_error", out.err.Error())
			} else {
				a.emitEvent("subtitle_done", map[string]interface{}{
					"requestId": out.reqID,
					"source":    out.res.Source,
					"target":    out.res.Target,
					"status":    out.res.Status,
					"latencyMs": out.latencyMs,
				})

				if out.res.Status == "ok" && strings.TrimSpace(out.res.Target) != "" {
					lastSource = out.res.Source
					lastTarget = out.res.Target
					history = appendHistory(history, out.res.Source, out.res.Target)
					if cfg.SceneMode == SceneModeDialog {
						cacheKey := fmt.Sprintf("%s|%x", cacheScope, out.dhash)
						a.cache.Put(cacheKey, out.dhash, out.res)
					}
				}
			}

			if pendingFrame != nil {
				next := pendingFrame
				pendingFrame = nil
				launchTranslation(next.jpegBytes, next.dhash, next.force)
			}
		}
	}
}

func appendHistory(history []DialogueTurn, src, tgt string) []DialogueTurn {
	if strings.TrimSpace(tgt) == "" {
		return history
	}
	if len(history) > 0 {
		last := history[len(history)-1]
		if last.Target == tgt && last.Source == src {
			return history
		}
	}
	history = append(history, DialogueTurn{Source: src, Target: tgt})
	if len(history) > 5 {
		history = history[len(history)-5:]
	}
	return history
}
