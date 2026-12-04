package main

import (
	"context"
	"encoding/json"
	"fmt"
	"image"
	"image/color"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

func makeTestImage(w, h int, bg color.RGBA, block *image.Rectangle, fg color.RGBA) *image.RGBA {
	img := image.NewRGBA(image.Rect(0, 0, w, h))
	for y := 0; y < h; y++ {
		for x := 0; x < w; x++ {
			c := bg
			if block != nil && x >= block.Min.X && x < block.Max.X && y >= block.Min.Y && y < block.Max.Y {
				c = fg
			}
			img.SetRGBA(x, y, c)
		}
	}
	return img
}

func TestChangeDetector_TypewriterDebounceAndMaxWait(t *testing.T) {
	cfg := DetectorConfig{
		SceneMode:          SceneModeDialog,
		PollInterval:       100 * time.Millisecond,
		DebounceDuration:   250 * time.Millisecond,
		MaxWaitDuration:    700 * time.Millisecond,
		MinTriggerInterval: 300 * time.Millisecond,
		DiffThreshold:      0.015,
	}
	det := NewChangeDetector(cfg)
	t0 := time.Unix(1700000000, 0)

	bg := color.RGBA{R: 20, G: 25, B: 35, A: 255}
	fg := color.RGBA{R: 245, G: 245, B: 245, A: 255}

	// 1. 首帧应立即触发
	b1 := image.Rect(10, 20, 60, 45)
	img1 := makeTestImage(320, 120, bg, &b1, fg)
	trig, reason := det.Feed(img1, t0)
	if !trig || reason != "initial" {
		t.Fatalf("expected initial trigger, got trig=%v reason=%q", trig, reason)
	}

	// 2. 相同画面不应重复触发
	trig, _ = det.Feed(img1, t0.Add(150*time.Millisecond))
	if trig {
		t.Fatalf("expected no trigger on identical frame")
	}

	// 3. 模拟打字机逐字出现（连续两帧发生变化）
	b2 := image.Rect(10, 20, 140, 45)
	img2 := makeTestImage(320, 120, bg, &b2, fg)
	trig, _ = det.Feed(img2, t0.Add(350*time.Millisecond))
	if trig {
		t.Fatalf("expected debounce wait while text is still changing")
	}

	b3 := image.Rect(10, 20, 220, 45)
	img3 := makeTestImage(320, 120, bg, &b3, fg)
	trig, _ = det.Feed(img3, t0.Add(500*time.Millisecond))
	if trig {
		t.Fatalf("expected debounce wait on second typing frame")
	}

	// 4. 静止未达到 DebounceDuration(250ms) 前不触发
	trig, _ = det.Feed(img3, t0.Add(650*time.Millisecond))
	if trig {
		t.Fatalf("expected not triggered before debounce elapsed")
	}

	// 5. 超过 DebounceDuration 后触发 stabilized
	trig, reason = det.Feed(img3, t0.Add(780*time.Millisecond))
	if !trig || reason != "stabilized" {
		t.Fatalf("expected stabilized trigger, got trig=%v reason=%q", trig, reason)
	}

	// 6. 持续每帧都在变化（未停顿）时，达到 MaxWaitDuration(700ms) 必须立即触发 max_wait
	base := t0.Add(1200 * time.Millisecond)
	triggeredMaxWait := false
	for step := 1; step <= 8; step++ {
		rect := image.Rect(10, 50, 10+step*35, 85)
		frame := makeTestImage(320, 120, bg, &rect, fg)
		trig, reason = det.Feed(frame, base.Add(time.Duration(step*120)*time.Millisecond))
		if trig {
			if reason != "max_wait" {
				t.Fatalf("expected max_wait reason, got %q", reason)
			}
			triggeredMaxWait = true
			break
		}
	}
	if !triggeredMaxWait {
		t.Fatalf("expected max_wait trigger during continuous per-frame changes")
	}
}

func TestChangeDetector_ContinuousChatMessagesTrigger(t *testing.T) {
	cfg := DefaultDetectorConfig(SceneModeChat)
	det := NewChangeDetector(cfg)
	t0 := time.Unix(1700000500, 0)

	bg := color.RGBA{R: 12, G: 18, B: 28, A: 255}
	fg := color.RGBA{R: 250, G: 215, B: 80, A: 255}

	initRect := image.Rect(10, 10, 120, 30)
	trig, _ := det.Feed(makeTestImage(320, 120, bg, &initRect, fg), t0)
	if !trig {
		t.Fatalf("expected initial trigger in chat mode")
	}

	// 模拟网游聊天框每 200ms 不停刷新新消息，验证会定期触发而不是一直等待静止
	triggers := 0
	for i := 1; i <= 12; i++ {
		r := image.Rect(10, (i*9)%90, 260, (i*9)%90+16)
		frame := makeTestImage(320, 120, bg, &r, fg)
		trig, _ := det.Feed(frame, t0.Add(time.Duration(i*200)*time.Millisecond))
		if trig {
			triggers++
		}
	}
	if triggers < 2 {
		t.Fatalf("expected multiple periodic triggers for continuous chat updates, got %d", triggers)
	}
}

func TestChangeDetector_SmallSingleLineChatAndHeartbeat(t *testing.T) {
	cfg := DefaultDetectorConfig(SceneModeChat)
	det := NewChangeDetector(cfg)
	t0 := time.Unix(1700000800, 0)

	bg := color.RGBA{R: 15, G: 20, B: 30, A: 255}
	fg := color.RGBA{R: 240, G: 240, B: 240, A: 255}

	// 1. 初始图（无前景）
	baseImg := makeTestImage(600, 200, bg, nil, fg)
	trig, _ := det.Feed(baseImg, t0)
	if !trig {
		t.Fatalf("expected initial trigger")
	}

	// 2. 极小区域变化（约 0.5%，模拟聊天框新出现 1 条短文字），应能被 chat 模式灵敏捕捉并防抖触发
	smallLine := image.Rect(20, 170, 50, 190) // 30x20 / (600x200) = 0.5% >= 0.3%
	imgSmall := makeTestImage(600, 200, bg, &smallLine, fg)
	trig, _ = det.Feed(imgSmall, t0.Add(200*time.Millisecond))
	if trig {
		t.Fatalf("expected debounce wait before triggering small line")
	}
	trig, reason := det.Feed(imgSmall, t0.Add(700*time.Millisecond))
	if !trig || reason != "stabilized" {
		t.Fatalf("expected stabilized trigger for small single-line chat update, got trig=%v reason=%q", trig, reason)
	}

	// 3. 极微弱变化（约 0.2%，低于 0.3% 阈值但 >= 0.12%），经过 2.5s 后应通过 heartbeat 兜底触发
	tinyLine := image.Rect(20, 170, 62, 190) // 新增 12x20 / (600x200) = 0.2%
	imgTiny := makeTestImage(600, 200, bg, &tinyLine, fg)
	trig, _ = det.Feed(imgTiny, t0.Add(1500*time.Millisecond))
	if trig {
		t.Fatalf("expected sub-threshold change not to trigger immediately")
	}
	trig, reason = det.Feed(imgTiny, t0.Add(3400*time.Millisecond))
	if !trig || reason != "heartbeat" {
		t.Fatalf("expected heartbeat trigger after 2.5s for tiny chat diff, got trig=%v reason=%q", trig, reason)
	}
}

func TestAction3AFeatureMaskIgnoresMildBackgroundShift(t *testing.T) {
	cfg := DefaultDetectorConfig(SceneModeAction3A)
	det := NewChangeDetector(cfg)
	t0 := time.Unix(1700001000, 0)

	bgA := color.RGBA{R: 35, G: 40, B: 50, A: 255}
	bgB := color.RGBA{R: 60, G: 65, B: 75, A: 255}
	imgA := makeTestImage(320, 120, bgA, nil, bgA)
	imgB := makeTestImage(320, 120, bgB, nil, bgB)

	trig, _ := det.Feed(imgA, t0)
	if !trig {
		t.Fatalf("expected initial trigger")
	}
	trig, _ = det.Feed(imgB, t0.Add(400*time.Millisecond))
	if trig {
		t.Fatalf("expected mild background brightness shift not to trigger")
	}
	trig, _ = det.Feed(imgB, t0.Add(1200*time.Millisecond))
	if trig {
		t.Fatalf("expected no stabilized trigger for mild background shift in action3a mode")
	}
}

func TestStreamParser_BilingualSplitChunks(t *testing.T) {
	var targetOut, sourceOut strings.Builder
	p := NewStreamParser(
		true,
		func(d string) { targetOut.WriteString(d) },
		func(d string) { sourceOut.WriteString(d) },
	)

	chunks := []string{
		"T",
		": 我会",
		"一直保护你。",
		"\nS",
		": 君をずっと",
		"守るから。",
	}
	for _, c := range chunks {
		p.Feed(c)
	}
	res := p.Finalize()

	if res.Status != "ok" {
		t.Fatalf("expected status ok, got %q", res.Status)
	}
	if res.Target != "我会一直保护你。" {
		t.Fatalf("unexpected target: %q", res.Target)
	}
	if res.Source != "君をずっと守るから。" {
		t.Fatalf("unexpected source: %q", res.Source)
	}
	if targetOut.String() != "我会一直保护你。" {
		t.Fatalf("unexpected streamed target: %q", targetOut.String())
	}
	if sourceOut.String() != "君をずっと守るから。" {
		t.Fatalf("unexpected streamed source: %q", sourceOut.String())
	}
}

func TestStreamParser_MultilineChatBilingual(t *testing.T) {
	var targetOut, sourceOut strings.Builder
	p := NewStreamParser(
		true,
		func(d string) { targetOut.WriteString(d) },
		func(d string) { sourceOut.WriteString(d) },
	)

	chunks := []string{
		"T: [公告] 请勿轻信",
		"陌生人交易\n玩家A：出售水墨",
		"戒指\nS",
		": [Notice] Beware of scams\n",
		"PlayerA: S>INK RING",
	}
	for _, c := range chunks {
		p.Feed(c)
	}
	res := p.Finalize()

	wantT := "[公告] 请勿轻信陌生人交易\n玩家A：出售水墨戒指"
	wantS := "[Notice] Beware of scams\nPlayerA: S>INK RING"
	if res.Status != "ok" || res.Target != wantT || res.Source != wantS {
		t.Fatalf("unexpected multiline chat result: %+v", res)
	}
}

func TestStreamParser_NoneAndSameAcrossChunks(t *testing.T) {
	for _, token := range []string{"NONE", "SAME"} {
		var tgt strings.Builder
		p := NewStreamParser(true, func(d string) { tgt.WriteString(d) }, nil)
		p.Feed(token[:2])
		p.Feed(token[2:])
		res := p.Finalize()
		want := strings.ToLower(token)
		if res.Status != want {
			t.Fatalf("token %s: expected status %q, got %q", token, want, res.Status)
		}
		if tgt.Len() != 0 {
			t.Fatalf("token %s: expected nothing streamed to target, got %q", token, tgt.String())
		}
	}
}

func TestTranslationCache_DHashAndLRU(t *testing.T) {
	cache := NewTranslationCache(2)
	bg := color.RGBA{R: 15, G: 15, B: 20, A: 255}
	fg := color.RGBA{R: 250, G: 250, B: 250, A: 255}
	b1 := image.Rect(30, 30, 260, 70)
	img1 := makeTestImage(320, 120, bg, &b1, fg)
	h1 := ComputeDHash(img1)

	scope := "auto|简体中文|true|"
	cache.Put(scope+"|k1", h1, TranslateResult{Status: "ok", Source: "Hello", Target: "你好"})

	got, ok := cache.FindByDHash(scope, h1, 2)
	if !ok || got.Target != "你好" {
		t.Fatalf("expected cache hit for h1, got ok=%v res=%+v", ok, got)
	}

	cache.Put(scope+"|k2", h1^0xFFFF, TranslateResult{Status: "ok", Target: "二"})
	cache.Put(scope+"|k3", h1^0xF0F0, TranslateResult{Status: "ok", Target: "三"})

	if _, ok := cache.FindByDHash(scope, h1, 0); ok {
		t.Fatalf("expected k1 to be evicted by LRU capacity=2")
	}
}

func TestGeminiVisionClient_ThinkingStrategiesAndFallback(t *testing.T) {
	// 场景 1: gemini-3.5-flash-lite 首次发送 MINIMAL -> 400 降级到 LOW 成功 -> 第二次缓存直接发 LOW
	var gen3Calls atomic.Int32
	srv3 := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		n := gen3Calls.Add(1)
		var body geminiGenerateRequest
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			t.Fatalf("decode request failed: %v", err)
		}
		tc := body.GenerationConfig.ThinkingConfig
		if tc == nil || tc.ThinkingBudget != nil {
			t.Fatalf("expected thinkingLevel without thinkingBudget for gemini-3.x, got %+v", tc)
		}
		if n == 1 {
			if tc.ThinkingLevel != "MINIMAL" {
				t.Fatalf("expected first call for gemini-3.5-flash-lite to try MINIMAL, got %q", tc.ThinkingLevel)
			}
			w.WriteHeader(http.StatusBadRequest)
			_, _ = w.Write([]byte(`{"error":{"code":400,"message":"Request contains an invalid argument.","status":"INVALID_ARGUMENT"}}`))
			return
		}
		if tc.ThinkingLevel != "LOW" {
			t.Fatalf("expected call #%d to use LOW after fallback/cache, got %q", n, tc.ThinkingLevel)
		}
		w.Header().Set("Content-Type", "text/event-stream")
		_, _ = fmt.Fprint(w, "data: {\"candidates\":[{\"content\":{\"parts\":[{\"text\":\"T:你好冒险岛\\nS:Hello MapleStory\"}]}}]}\n\n")
	}))
	defer srv3.Close()

	client := NewGeminiVisionClient()
	client.endpointFormat = srv3.URL + "/models/%s?key=%s"

	req3 := TranslateRequest{
		APIKey:         "test-key",
		Model:          "gemini-3.5-flash-lite",
		SceneMode:      SceneModeChat,
		ImageJPEG:      []byte{0xFF, 0xD8, 0xFF, 0xD9},
		SourceLang:     "auto",
		TargetLang:     "简体中文",
		Bilingual:      true,
		FastNoThinking: true,
	}

	res, err := client.StreamTranslate(context.Background(), req3, nil, nil)
	if err != nil {
		t.Fatalf("expected retry fallback to succeed, got err: %v", err)
	}
	if res.Status != "ok" || res.Target != "你好冒险岛" || res.Source != "Hello MapleStory" {
		t.Fatalf("unexpected result after fallback: %+v", res)
	}
	res2, err := client.StreamTranslate(context.Background(), req3, nil, nil)
	if err != nil || res2.Target != "你好冒险岛" {
		t.Fatalf("expected second request to hit cache and succeed, got res=%+v err=%v", res2, err)
	}
	if got := gen3Calls.Load(); got != 3 {
		t.Fatalf("expected 3 HTTP calls total (1 fail + 1 retry + 1 cached), got %d", got)
	}

	// 场景 2: gemini-4-hydrogen 直接发送 thinkingLevel=LOW（无 thinkingBudget）一次成功
	var gen4SeenLevel string
	var gen4SawBudget bool
	srv4 := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body geminiGenerateRequest
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			t.Fatalf("decode gen4 request failed: %v", err)
		}
		if body.GenerationConfig.ThinkingConfig != nil {
			gen4SeenLevel = body.GenerationConfig.ThinkingConfig.ThinkingLevel
			gen4SawBudget = body.GenerationConfig.ThinkingConfig.ThinkingBudget != nil
		}
		w.Header().Set("Content-Type", "text/event-stream")
		_, _ = fmt.Fprint(w, "data: {\"candidates\":[{\"content\":{\"parts\":[{\"text\":\"测试成功\"}]}}]}\n\n")
	}))
	defer srv4.Close()

	client4 := NewGeminiVisionClient()
	client4.endpointFormat = srv4.URL + "/models/%s?key=%s"
	req4 := TranslateRequest{
		APIKey:         "test-key",
		Model:          "gemini-4-hydrogen",
		ImageJPEG:      []byte{0xFF, 0xD8, 0xFF, 0xD9},
		FastNoThinking: true,
	}
	res4, err := client4.StreamTranslate(context.Background(), req4, nil, nil)
	if err != nil || res4.Target != "测试成功" {
		t.Fatalf("expected gemini-4-hydrogen to succeed, got res=%+v err=%v", res4, err)
	}
	if gen4SeenLevel != "LOW" || gen4SawBudget {
		t.Fatalf("expected gemini-4-hydrogen thinkingLevel=LOW and nil thinkingBudget, got level=%q sawBudget=%v", gen4SeenLevel, gen4SawBudget)
	}

	// 场景 3: gemini-2.5-flash-lite 直接发送 thinkingBudget=0
	var seenBudget *int
	srv25 := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body geminiGenerateRequest
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			t.Fatalf("decode gen25 request failed: %v", err)
		}
		if body.GenerationConfig.ThinkingConfig != nil {
			seenBudget = body.GenerationConfig.ThinkingConfig.ThinkingBudget
		}
		w.Header().Set("Content-Type", "text/event-stream")
		_, _ = fmt.Fprint(w, "data: {\"candidates\":[{\"content\":{\"parts\":[{\"text\":\"关闭成功\"}]}}]}\n\n")
	}))
	defer srv25.Close()

	client25 := NewGeminiVisionClient()
	client25.endpointFormat = srv25.URL + "/models/%s?key=%s"
	req25 := TranslateRequest{
		APIKey:         "test-key",
		Model:          "gemini-2.5-flash-lite",
		ImageJPEG:      []byte{0xFF, 0xD8, 0xFF, 0xD9},
		FastNoThinking: true,
	}
	res25, err := client25.StreamTranslate(context.Background(), req25, nil, nil)
	if err != nil || res25.Target != "关闭成功" {
		t.Fatalf("expected gemini-2.5-flash-lite to succeed, got res=%+v err=%v", res25, err)
	}
	if seenBudget == nil || *seenBudget != 0 {
		t.Fatalf("expected gemini-2.5-flash-lite thinkingBudget=0, got %v", seenBudget)
	}
}
