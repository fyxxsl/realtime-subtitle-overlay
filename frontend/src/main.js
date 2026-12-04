import './style.css';
import './app.css';

const STORAGE_KEY = 'game_subtitle_overlay_prefs_v1';

const ROI_PRESETS = {
    '3a': { x: 0.15, y: 0.72, w: 0.70, h: 0.22 },
    'jrpg': { x: 0.08, y: 0.62, w: 0.84, h: 0.33 },
    'chat': { x: 0.01, y: 0.58, w: 0.55, h: 0.30 },
    'full': { x: 0.0, y: 0.0, w: 1.0, h: 1.0 },
};

const el = {
    setupPanel: document.getElementById('setup-panel'),
    overlayPanel: document.getElementById('overlay-panel'),
    screenPicker: document.getElementById('screen-picker'),

    minBtn: document.getElementById('minBtn'),
    closeBtn: document.getElementById('closeBtn'),
    apiKeyInput: document.getElementById('apiKeyInput'),
    toggleKeyBtn: document.getElementById('toggleKeyBtn'),
    rememberKey: document.getElementById('rememberKey'),
    modelSelect: document.getElementById('modelSelect'),
    customModelInput: document.getElementById('customModelInput'),

    targetSelect: document.getElementById('targetSelect'),
    refreshTargetBtn: document.getElementById('refreshTargetBtn'),
    openScreenPickerBtn: document.getElementById('openScreenPickerBtn'),
    capturePreviewBtn: document.getElementById('capturePreviewBtn'),

    setupRoiPlaceholder: document.getElementById('setupRoiPlaceholder'),
    setupRoiImg: document.getElementById('setupRoiImg'),
    setupRoiBadge: document.getElementById('setupRoiBadge'),

    sourceLang: document.getElementById('sourceLang'),
    targetLang: document.getElementById('targetLang'),
    sceneBtns: Array.from(document.querySelectorAll('.mode-btn[data-scene]')),

    bilingualToggle: document.getElementById('bilingualToggle'),
    fastThinkingToggle: document.getElementById('fastThinkingToggle'),
    followWindowToggle: document.getElementById('followWindowToggle'),
    subtitleColor: document.getElementById('subtitleColor'),
    fontSizeRange: document.getElementById('fontSizeRange'),
    fontSizeVal: document.getElementById('fontSizeVal'),
    bgOpacityRange: document.getElementById('bgOpacityRange'),
    bgOpacityVal: document.getElementById('bgOpacityVal'),
    captureMode: document.getElementById('captureMode'),
    proxyUrlInput: document.getElementById('proxyUrlInput'),
    glossaryInput: document.getElementById('glossaryInput'),

    startButton: document.getElementById('startButton'),
    quitButton: document.getElementById('quitButton'),

    statusDot: document.getElementById('statusDot'),
    overlayTargetTitle: document.getElementById('overlayTargetTitle'),
    latencyBadge: document.getElementById('latencyBadge'),
    pauseBtn: document.getElementById('pauseBtn'),
    forceBtn: document.getElementById('forceBtn'),
    reselectRoiBtn: document.getElementById('reselectRoiBtn'),
    passthroughBtn: document.getElementById('passthroughBtn'),
    stopButton: document.getElementById('stopButton'),
    passthroughHint: document.getElementById('passthroughHint'),
    subtitleArea: document.getElementById('subtitleArea'),
    statusBanner: document.getElementById('statusBanner'),
    subtitleLines: document.getElementById('subtitleLines'),
    resizeHandle: document.getElementById('resizeHandle'),

    pickerBox: document.getElementById('pickerBox'),
    pickerToolbar: document.getElementById('pickerToolbar'),
    pickerCoordBadge: document.getElementById('pickerCoordBadge'),
    pickerCancelBtn: document.getElementById('pickerCancelBtn'),
    pickerConfirmBtn: document.getElementById('pickerConfirmBtn'),
};

let state = {
    sceneMode: 'dialog',
    roi: { ...ROI_PRESETS.jrpg },
    draftPickerRoi: { ...ROI_PRESETS.jrpg },
    pickerReturnView: 'setup',
    bilingual: true,
    fastNoThinking: true,
    followWindow: true,
    subtitleColor: '#ffffff',
    fontSize: 20,
    bgOpacity: 45,
    activeRequestId: 0,
    pendingShiftToHistory: false,
    currentSource: '',
    currentTarget: '',
    historyLine: null,
    isRunning: false,
    isPaused: false,
    isPassthrough: false,
    lastTargetHwnd: '',
    lastCaptureMode: 'auto',
};

function api() {
    return window.go && window.go.main && window.go.main.App;
}

function clamp(v, minV, maxV) {
    return Math.min(maxV, Math.max(minV, v));
}

function normalizeRoi(r) {
    const x = clamp(r.x, 0, 0.96);
    const y = clamp(r.y, 0, 0.96);
    const w = clamp(r.w, 0.04, 1 - x);
    const h = clamp(r.h, 0.04, 1 - y);
    return { x, y, w, h };
}

function formatRoiBadge(roi) {
    const x = Math.round(roi.x * 100);
    const y = Math.round(roi.y * 100);
    const w = Math.round(roi.w * 100);
    const h = Math.round(roi.h * 100);
    return `${x}%, ${y}% · ${w}%×${h}%`;
}

function updateSetupRoiBadge() {
    if (el.setupRoiBadge) {
        el.setupRoiBadge.textContent = formatRoiBadge(state.roi);
    }
}

function renderScreenPickerBox() {
    if (!el.pickerBox || !el.screenPicker) return;
    const r = state.draftPickerRoi;
    const sw = window.innerWidth || 1280;
    const sh = window.innerHeight || 720;

    const left = r.x * sw;
    const top = r.y * sh;
    const width = r.w * sw;
    const height = r.h * sh;

    el.pickerBox.style.left = `${left}px`;
    el.pickerBox.style.top = `${top}px`;
    el.pickerBox.style.width = `${width}px`;
    el.pickerBox.style.height = `${height}px`;

    if (el.pickerCoordBadge) {
        el.pickerCoordBadge.textContent = formatRoiBadge(r);
    }

    // 浮动工具栏自动定位在选框外侧（优先下方，若下方不够则放上方，最满时靠右下角）
    if (el.pickerToolbar) {
        const tbW = el.pickerToolbar.offsetWidth || 460;
        const tbH = el.pickerToolbar.offsetHeight || 40;
        let tbLeft = clamp(left, 12, Math.max(12, sw - tbW - 12));
        let tbTop = top + height + 10;
        if (tbTop + tbH > sh - 12) {
            tbTop = top - tbH - 10;
        }
        if (tbTop < 44) {
            tbTop = clamp(sh - tbH - 16, 44, sh - tbH - 10);
        }
        el.pickerToolbar.style.left = `${tbLeft}px`;
        el.pickerToolbar.style.top = `${tbTop}px`;
    }
}

function initScreenPickerDrag() {
    if (!el.screenPicker || !el.pickerBox) return;

    let action = null; // 'draw' | 'move' | 'nw'|'n'|'ne'|'e'|'se'|'s'|'sw'|'w'
    let startX = 0;
    let startY = 0;
    let startRoi = null;

    el.screenPicker.addEventListener('mousedown', (e) => {
        if (e.button !== 0) return;
        if (el.pickerToolbar && el.pickerToolbar.contains(e.target)) return;

        e.preventDefault();
        const sw = Math.max(window.innerWidth, 1);
        const sh = Math.max(window.innerHeight, 1);
        startX = e.clientX / sw;
        startY = e.clientY / sh;
        startRoi = { ...state.draftPickerRoi };

        const handleDir = e.target.dataset ? e.target.dataset.dir : '';
        if (handleDir) {
            action = handleDir;
        } else if (e.target === el.pickerBox) {
            action = 'move';
        } else {
            action = 'draw';
        }
    });

    window.addEventListener('mousemove', (e) => {
        if (!action || !startRoi) return;
        const sw = Math.max(window.innerWidth, 1);
        const sh = Math.max(window.innerHeight, 1);
        const curX = clamp(e.clientX / sw, 0, 1);
        const curY = clamp(e.clientY / sh, 0, 1);
        const dx = curX - startX;
        const dy = curY - startY;

        let { x, y, w, h } = startRoi;
        const minSize = 0.04;

        if (action === 'draw') {
            const nx = Math.min(startX, curX);
            const ny = Math.min(startY, curY);
            const nw = Math.max(Math.abs(curX - startX), minSize);
            const nh = Math.max(Math.abs(curY - startY), minSize);
            state.draftPickerRoi = normalizeRoi({ x: nx, y: ny, w: nw, h: nh });
        } else if (action === 'move') {
            x = clamp(startRoi.x + dx, 0, 1 - startRoi.w);
            y = clamp(startRoi.y + dy, 0, 1 - startRoi.h);
            state.draftPickerRoi = { x, y, w: startRoi.w, h: startRoi.h };
        } else {
            let left = x;
            let top = y;
            let right = x + w;
            let bottom = y + h;

            if (action.includes('w')) left = clamp(startRoi.x + dx, 0, right - minSize);
            if (action.includes('e')) right = clamp(startRoi.x + startRoi.w + dx, left + minSize, 1);
            if (action.includes('n')) top = clamp(startRoi.y + dy, 0, bottom - minSize);
            if (action.includes('s')) bottom = clamp(startRoi.y + startRoi.h + dy, top + minSize, 1);

            state.draftPickerRoi = normalizeRoi({
                x: left,
                y: top,
                w: right - left,
                h: bottom - top,
            });
        }
        renderScreenPickerBox();
    });

    window.addEventListener('mouseup', () => {
        action = null;
        startRoi = null;
    });

    window.addEventListener('resize', () => {
        if (!el.screenPicker.classList.contains('hidden')) {
            renderScreenPickerBox();
        }
    });

    window.addEventListener('keydown', (e) => {
        if (el.screenPicker.classList.contains('hidden')) return;
        if (e.key === 'Enter') {
            e.preventDefault();
            confirmScreenPicker();
        } else if (e.key === 'Escape') {
            e.preventDefault();
            cancelScreenPicker();
        }
    });
}

function savePrefs() {
    const remember = el.rememberKey ? el.rememberKey.checked : true;
    const data = {
        rememberKey: remember,
        apiKey: remember && el.apiKeyInput ? el.apiKeyInput.value.trim() : '',
        modelSelect: el.modelSelect ? el.modelSelect.value : 'gemini-3.8-flash',
        customModel: el.customModelInput ? el.customModelInput.value.trim() : '',
        roi: state.roi,
        sourceLang: el.sourceLang ? el.sourceLang.value : 'auto',
        targetLang: el.targetLang ? el.targetLang.value : '简体中文',
        sceneMode: state.sceneMode,
        bilingual: el.bilingualToggle ? el.bilingualToggle.checked : true,
        fastNoThinking: el.fastThinkingToggle ? el.fastThinkingToggle.checked : true,
        followWindow: el.followWindowToggle ? el.followWindowToggle.checked : true,
        subtitleColor: el.subtitleColor ? el.subtitleColor.value : '#ffffff',
        fontSize: el.fontSizeRange ? Number(el.fontSizeRange.value) : 20,
        bgOpacity: el.bgOpacityRange ? Number(el.bgOpacityRange.value) : 45,
        captureMode: el.captureMode ? el.captureMode.value : 'auto',
        proxyUrl: el.proxyUrlInput ? el.proxyUrlInput.value.trim() : '',
        glossary: el.glossaryInput ? el.glossaryInput.value : '',
    };
    try {
        localStorage.setItem(STORAGE_KEY, JSON.stringify(data));
    } catch (err) {
        console.warn('savePrefs failed:', err);
    }
}

function restorePrefs() {
    try {
        const raw = localStorage.getItem(STORAGE_KEY);
        if (!raw) return;
        const p = JSON.parse(raw);
        if (el.rememberKey) el.rememberKey.checked = p.rememberKey !== false;
        if (el.apiKeyInput && p.rememberKey !== false && p.apiKey) {
            el.apiKeyInput.value = p.apiKey;
        }
        if (p.modelSelect && el.modelSelect) {
            const hasOpt = Array.from(el.modelSelect.options).some((o) => o.value === p.modelSelect);
            el.modelSelect.value = hasOpt ? p.modelSelect : '__custom__';
        }
        if (el.customModelInput && p.customModel) {
            el.customModelInput.value = p.customModel;
        }
        syncCustomModelVisibility();

        if (p.roi && typeof p.roi.w === 'number') {
            state.roi = normalizeRoi(p.roi);
        }
        if (p.sourceLang && el.sourceLang) el.sourceLang.value = p.sourceLang;
        if (p.targetLang && el.targetLang) el.targetLang.value = p.targetLang;
        if (p.sceneMode === 'action3a' || p.sceneMode === 'dialog' || p.sceneMode === 'chat') {
            state.sceneMode = p.sceneMode;
        }
        updateSceneButtons();

        if (el.bilingualToggle && typeof p.bilingual === 'boolean') {
            el.bilingualToggle.checked = p.bilingual;
            state.bilingual = p.bilingual;
        }
        if (el.fastThinkingToggle && typeof p.fastNoThinking === 'boolean') {
            el.fastThinkingToggle.checked = p.fastNoThinking;
            state.fastNoThinking = p.fastNoThinking;
        }
        if (el.followWindowToggle && typeof p.followWindow === 'boolean') {
            el.followWindowToggle.checked = p.followWindow;
            state.followWindow = p.followWindow;
        }
        if (p.subtitleColor && el.subtitleColor) {
            el.subtitleColor.value = p.subtitleColor;
            state.subtitleColor = p.subtitleColor;
        }
        if (typeof p.fontSize === 'number' && el.fontSizeRange) {
            el.fontSizeRange.value = String(p.fontSize);
            state.fontSize = p.fontSize;
        }
        if (typeof p.bgOpacity === 'number' && el.bgOpacityRange) {
            el.bgOpacityRange.value = String(p.bgOpacity);
            state.bgOpacity = p.bgOpacity;
        }
        if (p.captureMode && el.captureMode) el.captureMode.value = p.captureMode;
        if (p.proxyUrl && el.proxyUrlInput) el.proxyUrlInput.value = p.proxyUrl;
        if (p.glossary && el.glossaryInput) el.glossaryInput.value = p.glossary;
    } catch (err) {
        console.warn('restorePrefs failed:', err);
    }
    syncSlidersUI();
    updateSetupRoiBadge();
}

function syncSlidersUI() {
    if (el.fontSizeRange && el.fontSizeVal) {
        state.fontSize = Number(el.fontSizeRange.value);
        el.fontSizeVal.textContent = `${state.fontSize}px`;
    }
    if (el.bgOpacityRange && el.bgOpacityVal) {
        state.bgOpacity = Number(el.bgOpacityRange.value);
        el.bgOpacityVal.textContent = `${state.bgOpacity}%`;
    }
}

function syncCustomModelVisibility() {
    if (!el.modelSelect || !el.customModelInput) return;
    if (el.modelSelect.value === '__custom__') {
        el.customModelInput.classList.remove('hidden');
    } else {
        el.customModelInput.classList.add('hidden');
    }
}

function updateSceneButtons() {
    el.sceneBtns.forEach((btn) => {
        btn.classList.toggle('active', btn.dataset.scene === state.sceneMode);
    });
}

function getSelectedModel() {
    if (!el.modelSelect) return 'gemini-3.8-flash';
    if (el.modelSelect.value === '__custom__') {
        return (el.customModelInput && el.customModelInput.value.trim()) || 'gemini-3.8-flash';
    }
    return el.modelSelect.value || 'gemini-3.8-flash';
}

async function loadModels() {
    const appAPI = api();
    if (!appAPI || !appAPI.GetPresetModels || !el.modelSelect) return;
    try {
        const models = await appAPI.GetPresetModels();
        el.modelSelect.innerHTML = '';
        (models || []).forEach((m) => {
            const opt = document.createElement('option');
            opt.value = m.id;
            opt.textContent = `${m.name} — ${m.description}`;
            el.modelSelect.appendChild(opt);
        });
        const customOpt = document.createElement('option');
        customOpt.value = '__custom__';
        customOpt.textContent = '自定义模型 ID...';
        el.modelSelect.appendChild(customOpt);
    } catch (err) {
        console.error('loadModels error:', err);
    }
}

async function loadTargetWindows() {
    const appAPI = api();
    if (!appAPI || !appAPI.GetTargetWindows || !el.targetSelect) return;
    const prevVal = el.targetSelect.value;
    el.targetSelect.innerHTML = '';
    try {
        const list = await appAPI.GetTargetWindows();
        if (!list || list.length === 0) {
            const opt = document.createElement('option');
            opt.value = '';
            opt.textContent = '未检测到可见游戏/应用窗口，请点击刷新';
            el.targetSelect.appendChild(opt);
            return;
        }
        list.forEach((win) => {
            const opt = document.createElement('option');
            opt.value = win.hwnd;
            opt.textContent = win.display;
            opt.dataset.title = win.title || win.name;
            el.targetSelect.appendChild(opt);
        });
        if (prevVal && Array.from(el.targetSelect.options).some((o) => o.value === prevVal)) {
            el.targetSelect.value = prevVal;
        }
    } catch (err) {
        console.error('loadTargetWindows error:', err);
        const opt = document.createElement('option');
        opt.value = '';
        opt.textContent = '窗口枚举失败，请重试';
        el.targetSelect.appendChild(opt);
    }
}

async function refreshSetupROIPreview() {
    const appAPI = api();
    if (!appAPI || !appAPI.CaptureROIPreview) return;
    const hwnd = el.targetSelect ? el.targetSelect.value : '';
    const mode = el.captureMode ? el.captureMode.value : 'auto';
    if (!hwnd) return;

    el.setupRoiPlaceholder.textContent = '正在截取选中区域高清预览...';
    el.setupRoiPlaceholder.classList.remove('hidden');
    try {
        const preview = await appAPI.CaptureROIPreview(hwnd, mode, state.roi);
        if (!preview || !preview.imageDataUrl) {
            el.setupRoiPlaceholder.textContent = '未能获取到画面，请确认游戏未最小化';
            return;
        }
        el.setupRoiImg.onload = () => {
            el.setupRoiImg.classList.remove('hidden');
            el.setupRoiPlaceholder.classList.add('hidden');
        };
        el.setupRoiImg.src = preview.imageDataUrl;
    } catch (err) {
        el.setupRoiPlaceholder.textContent = `预览失败: ${err}`;
        el.setupRoiImg.classList.add('hidden');
    }
}

function setStatusDot(mode) {
    if (!el.statusDot) return;
    el.statusDot.className = `status-dot ${mode}`;
}

function renderSubtitles() {
    if (!el.subtitleLines) return;
    el.subtitleLines.innerHTML = '';
    el.subtitleLines.classList.toggle('chat-align', state.sceneMode === 'chat');

    const bgAlpha = clamp(state.bgOpacity / 100, 0, 0.9);
    const makeItem = (src, tgt, isHistory) => {
        if (!src && !tgt) return null;
        const item = document.createElement('div');
        item.className = isHistory ? 'subtitle-item history' : 'subtitle-item';
        item.style.background = `rgba(0, 0, 0, ${bgAlpha})`;

        if (state.bilingual && src) {
            const sDiv = document.createElement('div');
            sDiv.className = 'subtitle-source';
            sDiv.style.fontSize = `${Math.max(11, Math.round(state.fontSize * 0.68))}px`;
            sDiv.textContent = src;
            item.appendChild(sDiv);
        }

        if (tgt) {
            const tDiv = document.createElement('div');
            tDiv.className = 'subtitle-target';
            tDiv.style.color = state.subtitleColor;
            tDiv.style.fontSize = `${state.fontSize}px`;
            tDiv.textContent = tgt;
            item.appendChild(tDiv);
        }
        return item;
    };

    if (state.historyLine && state.sceneMode !== 'chat') {
        const hEl = makeItem(state.historyLine.source, state.historyLine.target, true);
        if (hEl) el.subtitleLines.appendChild(hEl);
    }
    const curEl = makeItem(state.currentSource, state.currentTarget, false);
    if (curEl) el.subtitleLines.appendChild(curEl);

    if (el.subtitleArea) {
        el.subtitleArea.scrollTop = el.subtitleArea.scrollHeight;
    }
}

function showView(view, skipWindowResize = false) {
    el.setupPanel.classList.toggle('hidden', view !== 'setup');
    el.overlayPanel.classList.toggle('hidden', view !== 'overlay');
    el.screenPicker.classList.toggle('hidden', view !== 'picker');

    if (!skipWindowResize) {
        const appAPI = api();
        if (appAPI && appAPI.SetWindowMode && (view === 'setup' || view === 'overlay')) {
            appAPI.SetWindowMode(view).catch(() => {});
        }
    }
}

async function openScreenPicker(fromView) {
    const appAPI = api();
    if (!appAPI || !appAPI.EnterScreenPicker) return;
    const hwnd = fromView === 'overlay' ? state.lastTargetHwnd : (el.targetSelect ? el.targetSelect.value : '');
    if (!hwnd) {
        alert('请先选择要锁定的游戏窗口');
        return;
    }

    state.pickerReturnView = fromView;
    state.draftPickerRoi = { ...state.roi };

    try {
        await appAPI.EnterScreenPicker(hwnd);
        showView('picker', true);
        setTimeout(() => {
            renderScreenPickerBox();
        }, 60);
    } catch (err) {
        alert(`无法进入透明框选模式: ${err}`);
    }
}

async function confirmScreenPicker() {
    state.roi = normalizeRoi(state.draftPickerRoi);
    updateSetupRoiBadge();
    savePrefs();

    const appAPI = api();
    if (appAPI && appAPI.ExitScreenPicker) {
        await appAPI.ExitScreenPicker(state.pickerReturnView).catch(() => {});
    }
    showView(state.pickerReturnView, true);

    if (state.pickerReturnView === 'overlay' && appAPI && appAPI.UpdateROI) {
        await appAPI.UpdateROI(state.roi).catch(() => {});
    } else if (state.pickerReturnView === 'setup') {
        setTimeout(() => {
            refreshSetupROIPreview();
        }, 120);
    }
}

async function cancelScreenPicker() {
    const appAPI = api();
    if (appAPI && appAPI.ExitScreenPicker) {
        await appAPI.ExitScreenPicker(state.pickerReturnView).catch(() => {});
    }
    showView(state.pickerReturnView, true);
}

function setupWailsEvents() {
    if (!(window.runtime && window.runtime.EventsOn)) return;

    window.runtime.EventsOn('engine_status', (msg) => {
        if (el.statusBanner && !state.currentTarget) {
            el.statusBanner.textContent = msg;
            el.statusBanner.classList.remove('error', 'hidden');
        }
        if (!state.isPaused) {
            setStatusDot('listening');
        }
    });

    window.runtime.EventsOn('engine_error', (errMsg) => {
        setStatusDot('error');
        if (el.statusBanner) {
            el.statusBanner.textContent = errMsg;
            el.statusBanner.classList.add('error');
            el.statusBanner.classList.remove('hidden');
        }
    });

    window.runtime.EventsOn('engine_paused', (paused) => {
        state.isPaused = !!paused;
        if (el.pauseBtn) {
            el.pauseBtn.textContent = paused ? '继续' : '暂停';
            el.pauseBtn.classList.toggle('active', !!paused);
        }
        setStatusDot(paused ? 'paused' : 'listening');
    });

    window.runtime.EventsOn('passthrough_changed', (enabled) => {
        state.isPassthrough = !!enabled;
        if (el.passthroughBtn) {
            el.passthroughBtn.classList.toggle('active', !!enabled);
            el.passthroughBtn.textContent = enabled ? '已穿透' : '穿透';
        }
        if (el.passthroughHint) {
            el.passthroughHint.classList.toggle('hidden', !enabled);
        }
    });

    window.runtime.EventsOn('hotkey_reselect_roi', () => {
        if (state.isRunning) {
            openScreenPicker('overlay');
        }
    });

    window.runtime.EventsOn('subtitle_start', (payload) => {
        const reqId = payload && payload.requestId ? payload.requestId : 0;
        state.activeRequestId = reqId;
        state.pendingShiftToHistory = true;
        setStatusDot('translating');
    });

    const shiftIfPending = () => {
        if (state.pendingShiftToHistory) {
            state.pendingShiftToHistory = false;
            if (state.currentTarget.trim() || state.currentSource.trim()) {
                state.historyLine = {
                    source: state.currentSource.trim(),
                    target: state.currentTarget.trim(),
                };
            }
            state.currentSource = '';
            state.currentTarget = '';
        }
    };

    window.runtime.EventsOn('subtitle_target_delta', (payload) => {
        if (!payload || payload.requestId !== state.activeRequestId) return;
        shiftIfPending();
        if (el.statusBanner) el.statusBanner.classList.add('hidden');
        state.currentTarget += payload.delta || '';
        renderSubtitles();
    });

    window.runtime.EventsOn('subtitle_source_delta', (payload) => {
        if (!payload || payload.requestId !== state.activeRequestId) return;
        shiftIfPending();
        if (el.statusBanner) el.statusBanner.classList.add('hidden');
        state.currentSource += payload.delta || '';
        renderSubtitles();
    });

    window.runtime.EventsOn('subtitle_done', (payload) => {
        if (!payload || payload.requestId !== state.activeRequestId) return;
        state.pendingShiftToHistory = false;
        setStatusDot(state.isPaused ? 'paused' : 'listening');

        if (payload.status === 'ok') {
            if (payload.target) state.currentTarget = payload.target;
            if (payload.source) state.currentSource = payload.source;
            if (el.statusBanner) el.statusBanner.classList.add('hidden');
            renderSubtitles();

            if (el.latencyBadge && typeof payload.latencyMs === 'number') {
                el.latencyBadge.textContent = payload.cached ? '0ms ⚡' : `${payload.latencyMs}ms`;
                el.latencyBadge.classList.remove('hidden');
            }
        } else if (payload.status === 'none') {
            if (!state.currentTarget && el.statusBanner) {
                el.statusBanner.textContent = '等待游戏对话字幕...';
                el.statusBanner.classList.remove('error', 'hidden');
            }
        }
    });
}

function initResizeHandle() {
    if (!el.resizeHandle) return;
    let resizing = false;
    let startX = 0;
    let startY = 0;
    let startW = 760;
    let startH = 195;

    el.resizeHandle.addEventListener('mousedown', (e) => {
        if (e.button !== 0) return;
        e.preventDefault();
        resizing = true;
        startX = e.screenX;
        startY = e.screenY;
        startW = window.innerWidth;
        startH = window.innerHeight;
    });

    window.addEventListener('mousemove', (e) => {
        if (!resizing) return;
        const nextW = Math.max(360, Math.round(startW + (e.screenX - startX)));
        const nextH = Math.max(110, Math.round(startH + (e.screenY - startY)));
        if (window.runtime && window.runtime.WindowSetSize) {
            window.runtime.WindowSetSize(nextW, nextH);
        }
    });

    window.addEventListener('mouseup', () => {
        resizing = false;
    });
}

function bindEvents() {
    if (el.minBtn) {
        el.minBtn.addEventListener('click', () => {
            if (window.runtime && window.runtime.WindowMinimise) window.runtime.WindowMinimise();
        });
    }
    const quitFn = () => {
        if (window.runtime && window.runtime.Quit) window.runtime.Quit();
    };
    if (el.closeBtn) el.closeBtn.addEventListener('click', quitFn);
    if (el.quitButton) el.quitButton.addEventListener('click', quitFn);

    if (el.toggleKeyBtn && el.apiKeyInput) {
        el.toggleKeyBtn.addEventListener('click', () => {
            const isPwd = el.apiKeyInput.type === 'password';
            el.apiKeyInput.type = isPwd ? 'text' : 'password';
            el.toggleKeyBtn.textContent = isPwd ? '隐藏' : '显示';
        });
    }

    if (el.modelSelect) {
        el.modelSelect.addEventListener('change', () => {
            syncCustomModelVisibility();
            savePrefs();
        });
    }
    if (el.customModelInput) {
        el.customModelInput.addEventListener('input', savePrefs);
    }

    if (el.refreshTargetBtn) {
        el.refreshTargetBtn.addEventListener('click', loadTargetWindows);
    }

    if (el.openScreenPickerBtn) {
        el.openScreenPickerBtn.addEventListener('click', () => openScreenPicker('setup'));
    }

    if (el.capturePreviewBtn) {
        el.capturePreviewBtn.addEventListener('click', () => {
            if (!el.targetSelect.value) {
                alert('请先选择目标游戏窗口');
                return;
            }
            refreshSetupROIPreview();
        });
    }

    document.querySelectorAll('.btn-preset[data-preset]').forEach((btn) => {
        btn.addEventListener('click', () => {
            const preset = ROI_PRESETS[btn.dataset.preset];
            if (!preset) return;
            if (btn.classList.contains('picker-preset')) {
                state.draftPickerRoi = { ...preset };
                renderScreenPickerBox();
            } else {
                state.roi = { ...preset };
                updateSetupRoiBadge();
                savePrefs();
                if (el.targetSelect && el.targetSelect.value) {
                    refreshSetupROIPreview();
                }
            }
        });
    });

    el.sceneBtns.forEach((btn) => {
        btn.addEventListener('click', () => {
            state.sceneMode = btn.dataset.scene;
            updateSceneButtons();
            savePrefs();
        });
    });

    [
        el.rememberKey,
        el.apiKeyInput,
        el.sourceLang,
        el.targetLang,
        el.bilingualToggle,
        el.fastThinkingToggle,
        el.followWindowToggle,
        el.subtitleColor,
        el.captureMode,
        el.proxyUrlInput,
        el.glossaryInput,
    ].forEach((node) => {
        if (!node) return;
        node.addEventListener('change', savePrefs);
    });

    if (el.fontSizeRange) {
        el.fontSizeRange.addEventListener('input', () => {
            syncSlidersUI();
            savePrefs();
        });
    }
    if (el.bgOpacityRange) {
        el.bgOpacityRange.addEventListener('input', () => {
            syncSlidersUI();
            savePrefs();
        });
    }

    if (el.startButton) {
        el.startButton.addEventListener('click', async () => {
            const appAPI = api();
            if (!appAPI || !appAPI.StartEngine) {
                alert('后端接口尚未就绪');
                return;
            }
            const apiKey = el.apiKeyInput ? el.apiKeyInput.value.trim() : '';
            if (!apiKey) {
                alert('请先输入 Gemini API Key');
                if (el.apiKeyInput) el.apiKeyInput.focus();
                return;
            }
            const targetHwnd = el.targetSelect ? el.targetSelect.value : '';
            if (!targetHwnd) {
                alert('请先选择要翻译的游戏窗口');
                return;
            }

            state.bilingual = el.bilingualToggle ? el.bilingualToggle.checked : true;
            state.fastNoThinking = el.fastThinkingToggle ? el.fastThinkingToggle.checked : true;
            state.followWindow = el.followWindowToggle ? el.followWindowToggle.checked : true;
            state.subtitleColor = el.subtitleColor ? el.subtitleColor.value : '#ffffff';
            syncSlidersUI();
            savePrefs();

            const selectedOpt = el.targetSelect.selectedOptions[0];
            const targetTitle = selectedOpt ? (selectedOpt.dataset.title || selectedOpt.textContent) : 'Game';

            state.lastTargetHwnd = targetHwnd;
            state.lastCaptureMode = el.captureMode ? el.captureMode.value : 'auto';
            state.historyLine = null;
            state.currentSource = '';
            state.currentTarget = '';
            state.isPaused = false;

            if (el.latencyBadge) el.latencyBadge.classList.add('hidden');
            if (el.overlayTargetTitle) el.overlayTargetTitle.textContent = targetTitle;
            if (el.statusBanner) {
                el.statusBanner.textContent = '正在启动视觉翻译...';
                el.statusBanner.classList.remove('error', 'hidden');
            }
            renderSubtitles();

            try {
                await appAPI.StartEngine({
                    apiKey,
                    model: getSelectedModel(),
                    targetHwnd,
                    targetTitle,
                    captureMode: state.lastCaptureMode,
                    sceneMode: state.sceneMode,
                    roi: state.roi,
                    sourceLang: el.sourceLang ? el.sourceLang.value : 'auto',
                    targetLang: el.targetLang ? el.targetLang.value : '简体中文',
                    bilingual: state.bilingual,
                    fastNoThinking: state.fastNoThinking,
                    followWindow: state.followWindow,
                    proxyUrl: el.proxyUrlInput ? el.proxyUrlInput.value.trim() : '',
                    glossary: el.glossaryInput ? el.glossaryInput.value.trim() : '',
                });
                state.isRunning = true;
                showView('overlay');
            } catch (err) {
                alert(`启动失败: ${err}`);
            }
        });
    }

    if (el.stopButton) {
        el.stopButton.addEventListener('click', async () => {
            const appAPI = api();
            if (appAPI && appAPI.StopEngine) {
                await appAPI.StopEngine().catch(() => {});
            }
            state.isRunning = false;
            state.isPaused = false;
            state.isPassthrough = false;
            if (el.pauseBtn) {
                el.pauseBtn.textContent = '暂停';
                el.pauseBtn.classList.remove('active');
            }
            if (el.passthroughBtn) {
                el.passthroughBtn.textContent = '穿透';
                el.passthroughBtn.classList.remove('active');
            }
            if (el.passthroughHint) el.passthroughHint.classList.add('hidden');
            showView('setup');
            loadTargetWindows();
        });
    }

    if (el.pauseBtn) {
        el.pauseBtn.addEventListener('click', () => {
            const appAPI = api();
            if (appAPI && appAPI.TogglePause) appAPI.TogglePause();
        });
    }

    if (el.forceBtn) {
        el.forceBtn.addEventListener('click', () => {
            const appAPI = api();
            if (appAPI && appAPI.TriggerManualCapture) appAPI.TriggerManualCapture().catch(() => {});
        });
    }

    if (el.passthroughBtn) {
        el.passthroughBtn.addEventListener('click', () => {
            const appAPI = api();
            if (appAPI && appAPI.ToggleMousePassthrough) appAPI.ToggleMousePassthrough().catch(() => {});
        });
    }

    if (el.reselectRoiBtn) {
        el.reselectRoiBtn.addEventListener('click', () => openScreenPicker('overlay'));
    }

    if (el.pickerCancelBtn) {
        el.pickerCancelBtn.addEventListener('click', cancelScreenPicker);
    }

    if (el.pickerConfirmBtn) {
        el.pickerConfirmBtn.addEventListener('click', confirmScreenPicker);
    }

    initScreenPickerDrag();
    initResizeHandle();
}

async function initApp() {
    await loadModels();
    restorePrefs();
    await loadTargetWindows();
    setupWailsEvents();
    updateSetupRoiBadge();
}

bindEvents();

if (document.readyState === 'loading') {
    document.addEventListener('DOMContentLoaded', () => {
        if (api()) {
            initApp();
        } else {
            window.addEventListener('wails:ready', initApp);
        }
    });
} else {
    if (api()) {
        initApp();
    } else {
        window.addEventListener('wails:ready', initApp);
    }
}
