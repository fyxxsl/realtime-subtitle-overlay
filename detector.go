package main

import (
	"bytes"
	"fmt"
	"image"
	"image/jpeg"
	"math/bits"
	"time"
)

const (
	SceneModeDialog   = "dialog"
	SceneModeChat     = "chat"
	SceneModeAction3A = "action3a"

	thumbSampleWidth = 240
	thumbMinHeight   = 24
)

// DetectorConfig 控制帧变化检测与防打字机抖动策略
type DetectorConfig struct {
	SceneMode          string
	PollInterval       time.Duration
	DebounceDuration   time.Duration
	MaxWaitDuration    time.Duration
	MinTriggerInterval time.Duration
	DiffThreshold      float64
}

// DefaultDetectorConfig 根据游戏场景返回推荐检测参数
func DefaultDetectorConfig(sceneMode string) DetectorConfig {
	switch sceneMode {
	case SceneModeAction3A:
		return DetectorConfig{
			SceneMode:          SceneModeAction3A,
			PollInterval:       200 * time.Millisecond,
			DebounceDuration:   280 * time.Millisecond,
			MaxWaitDuration:    900 * time.Millisecond,
			MinTriggerInterval: 750 * time.Millisecond,
			DiffThreshold:      0.020,
		}
	case SceneModeChat:
		return DetectorConfig{
			SceneMode:          SceneModeChat,
			PollInterval:       200 * time.Millisecond,
			DebounceDuration:   200 * time.Millisecond,
			MaxWaitDuration:    700 * time.Millisecond,
			MinTriggerInterval: 600 * time.Millisecond,
			DiffThreshold:      0.003,
		}
	default:
		return DetectorConfig{
			SceneMode:          SceneModeDialog,
			PollInterval:       180 * time.Millisecond,
			DebounceDuration:   260 * time.Millisecond,
			MaxWaitDuration:    900 * time.Millisecond,
			MinTriggerInterval: 350 * time.Millisecond,
			DiffThreshold:      0.005,
		}
	}
}

// ChangeDetector 实现 ROI 帧变化检测、防打字机稳定触发以及冷却控制
type ChangeDetector struct {
	cfg                DetectorConfig
	lastSeenSample     []uint8
	lastTriggeredFrame []uint8
	sampleW            int
	sampleH            int

	hasInitial    bool
	dirty         bool
	firstChangeAt time.Time
	lastChangeAt  time.Time
	lastTriggerAt time.Time
}

// NewChangeDetector 创建一个帧变化检测器
func NewChangeDetector(cfg DetectorConfig) *ChangeDetector {
	if cfg.PollInterval <= 0 {
		cfg = DefaultDetectorConfig(cfg.SceneMode)
	}
	return &ChangeDetector{cfg: cfg}
}

// Reset 清空历史帧与状态（例如重选区域或恢复监听时）
func (d *ChangeDetector) Reset() {
	d.lastSeenSample = nil
	d.lastTriggeredFrame = nil
	d.sampleW = 0
	d.sampleH = 0
	d.hasInitial = false
	d.dirty = false
	d.firstChangeAt = time.Time{}
	d.lastChangeAt = time.Time{}
	d.lastTriggerAt = time.Time{}
}

// Feed 输入最新抓帧图像，返回是否应触发视觉翻译及原因
func (d *ChangeDetector) Feed(img *image.RGBA, now time.Time) (bool, string) {
	if img == nil {
		return false, ""
	}
	sample, sw, sh := extractFeatureMap(img, d.cfg.SceneMode)
	if len(sample) == 0 {
		return false, ""
	}

	if !d.hasInitial || sw != d.sampleW || sh != d.sampleH {
		d.sampleW = sw
		d.sampleH = sh
		d.lastSeenSample = sample
		d.lastTriggeredFrame = append([]uint8(nil), sample...)
		d.hasInitial = true
		d.dirty = false
		d.lastTriggerAt = now
		return true, "initial"
	}

	stepDiff := computeFeatureDiff(d.lastSeenSample, sample, d.cfg.SceneMode)
	d.lastSeenSample = sample

	if stepDiff >= d.cfg.DiffThreshold {
		if !d.dirty {
			d.dirty = true
			d.firstChangeAt = now
		}
		d.lastChangeAt = now

		// 即使画面持续跳新消息/变化，达到 MaxWaitDuration 后也强制触发一次，避免饿死不翻译
		if now.Sub(d.firstChangeAt) >= d.cfg.MaxWaitDuration &&
			(d.lastTriggerAt.IsZero() || now.Sub(d.lastTriggerAt) >= d.cfg.MinTriggerInterval) {
			sinceTriggeredDiff := computeFeatureDiff(d.lastTriggeredFrame, sample, d.cfg.SceneMode)
			if sinceTriggeredDiff >= d.cfg.DiffThreshold {
				d.dirty = false
				d.lastTriggeredFrame = append([]uint8(nil), sample...)
				d.lastTriggerAt = now
				return true, "max_wait"
			}
		}
		return false, ""
	}

	if !d.dirty {
		// 聊天模式下低频微变兜底：若距上次触发已超 2.5s 且与已翻译画面存在极微小差异（>=0.12%），仍补触发一次防止漏翻细小单行消息
		if d.cfg.SceneMode == SceneModeChat &&
			!d.lastTriggerAt.IsZero() &&
			now.Sub(d.lastTriggerAt) >= 2500*time.Millisecond {
			sinceTriggeredDiff := computeFeatureDiff(d.lastTriggeredFrame, sample, d.cfg.SceneMode)
			if sinceTriggeredDiff >= 0.0012 {
				d.lastTriggeredFrame = append([]uint8(nil), sample...)
				d.lastTriggerAt = now
				return true, "heartbeat"
			}
		}
		return false, ""
	}

	// 检查冷却时间
	if !d.lastTriggerAt.IsZero() && now.Sub(d.lastTriggerAt) < d.cfg.MinTriggerInterval {
		return false, ""
	}

	stableEnough := now.Sub(d.lastChangeAt) >= d.cfg.DebounceDuration
	waitedTooLong := now.Sub(d.firstChangeAt) >= d.cfg.MaxWaitDuration
	if !stableEnough && !waitedTooLong {
		return false, ""
	}

	// 与上次实际翻译时的画面对比，防止动画瞬闪回原画面导致重复触发
	sinceTriggeredDiff := computeFeatureDiff(d.lastTriggeredFrame, sample, d.cfg.SceneMode)
	d.dirty = false
	if sinceTriggeredDiff < d.cfg.DiffThreshold {
		return false, ""
	}

	d.lastTriggeredFrame = append([]uint8(nil), sample...)
	d.lastTriggerAt = now
	if waitedTooLong && !stableEnough {
		return true, "max_wait"
	}
	return true, "stabilized"
}

// extractFeatureMap 将源图像缩放为轻量灰度图（action3a 模式下进一步提取高亮/高梯度文字特征掩码）
func extractFeatureMap(img *image.RGBA, sceneMode string) ([]uint8, int, int) {
	b := img.Bounds()
	sw, sh := b.Dx(), b.Dy()
	if sw <= 0 || sh <= 0 {
		return nil, 0, 0
	}

	tw := thumbSampleWidth
	if sw < tw {
		tw = sw
	}
	th := (sh * tw) / sw
	if th < thumbMinHeight {
		th = thumbMinHeight
	}
	if th > sh {
		th = sh
	}

	gray := make([]uint8, tw*th)
	for y := 0; y < th; y++ {
		sy := b.Min.Y + (y*sh)/th
		rowBase := y * tw
		for x := 0; x < tw; x++ {
			sx := b.Min.X + (x*sw)/tw
			off := img.PixOffset(sx, sy)
			r := uint32(img.Pix[off])
			g := uint32(img.Pix[off+1])
			bl := uint32(img.Pix[off+2])
			// ITU-R BT.601 快速整数亮度
			gray[rowBase+x] = uint8((r*299 + g*587 + bl*114) / 1000)
		}
	}

	if sceneMode != SceneModeAction3A {
		return gray, tw, th
	}

	// 3A 动作游戏模式：只保留高亮文字候选或锐利边缘，抑制镜头旋转与光影渐变
	mask := make([]uint8, tw*th)
	for y := 0; y < th; y++ {
		for x := 0; x < tw; x++ {
			idx := y*tw + x
			val := int(gray[idx])
			if val >= 180 {
				mask[idx] = 255
				continue
			}
			grad := 0
			if x+1 < tw {
				d := val - int(gray[idx+1])
				if d < 0 {
					d = -d
				}
				if d > grad {
					grad = d
				}
			}
			if y+1 < th {
				d := val - int(gray[idx+tw])
				if d < 0 {
					d = -d
				}
				if d > grad {
					grad = d
				}
			}
			if grad >= 48 {
				mask[idx] = 255
			}
		}
	}
	return mask, tw, th
}

func computeFeatureDiff(a, b []uint8, sceneMode string) float64 {
	if len(a) == 0 || len(a) != len(b) {
		return 1.0
	}
	changed := 0
	if sceneMode == SceneModeAction3A {
		for i := range a {
			if a[i] != b[i] {
				changed++
			}
		}
	} else {
		const pixelDiffCutoff = 12
		for i := range a {
			diff := int(a[i]) - int(b[i])
			if diff < 0 {
				diff = -diff
			}
			if diff > pixelDiffCutoff {
				changed++
			}
		}
	}
	return float64(changed) / float64(len(a))
}

// ComputeDHash 计算 64-bit 感知差异哈希（9x8 灰度横向比较），用于去重与 0ms 本地缓存命中
func ComputeDHash(img *image.RGBA) uint64 {
	if img == nil {
		return 0
	}
	b := img.Bounds()
	sw, sh := b.Dx(), b.Dy()
	if sw <= 0 || sh <= 0 {
		return 0
	}

	const cols = 9
	const rows = 8
	var vals [rows][cols]uint8
	for y := 0; y < rows; y++ {
		sy := b.Min.Y + (y*sh)/rows
		for x := 0; x < cols; x++ {
			sx := b.Min.X + (x*sw)/cols
			off := img.PixOffset(sx, sy)
			r := uint32(img.Pix[off])
			g := uint32(img.Pix[off+1])
			bl := uint32(img.Pix[off+2])
			vals[y][x] = uint8((r*299 + g*587 + bl*114) / 1000)
		}
	}

	var hash uint64
	var bitIdx uint
	for y := 0; y < rows; y++ {
		for x := 0; x < cols-1; x++ {
			if vals[y][x] > vals[y][x+1] {
				hash |= 1 << bitIdx
			}
			bitIdx++
		}
	}
	return hash
}

// HammingDistance 计算两个 64-bit 哈希的汉明距离
func HammingDistance(a, b uint64) int {
	return bits.OnesCount64(a ^ b)
}

// ResizeImageMaxWidth 按最大宽度双线性等比缩放图像（不放大）
func ResizeImageMaxWidth(src *image.RGBA, maxWidth int) *image.RGBA {
	if src == nil || maxWidth <= 0 {
		return src
	}
	b := src.Bounds()
	sw, sh := b.Dx(), b.Dy()
	if sw <= maxWidth || sw <= 0 || sh <= 0 {
		return src
	}

	dw := maxWidth
	dh := (sh * dw) / sw
	if dh < 1 {
		dh = 1
	}

	dst := image.NewRGBA(image.Rect(0, 0, dw, dh))
	scaleX := float64(sw) / float64(dw)
	scaleY := float64(sh) / float64(dh)

	for dy := 0; dy < dh; dy++ {
		fy := (float64(dy)+0.5)*scaleY - 0.5
		if fy < 0 {
			fy = 0
		}
		y0 := int(fy)
		y1 := y0 + 1
		if y1 >= sh {
			y1 = sh - 1
		}
		wy := fy - float64(y0)
		wy0 := 1.0 - wy

		for dx := 0; dx < dw; dx++ {
			fx := (float64(dx)+0.5)*scaleX - 0.5
			if fx < 0 {
				fx = 0
			}
			x0 := int(fx)
			x1 := x0 + 1
			if x1 >= sw {
				x1 = sw - 1
			}
			wx := fx - float64(x0)
			wx0 := 1.0 - wx

			o00 := src.PixOffset(b.Min.X+x0, b.Min.Y+y0)
			o10 := src.PixOffset(b.Min.X+x1, b.Min.Y+y0)
			o01 := src.PixOffset(b.Min.X+x0, b.Min.Y+y1)
			o11 := src.PixOffset(b.Min.X+x1, b.Min.Y+y1)

			w00 := wx0 * wy0
			w10 := wx * wy0
			w01 := wx0 * wy
			w11 := wx * wy

			do := dst.PixOffset(dx, dy)
			for c := 0; c < 3; c++ {
				val := float64(src.Pix[o00+c])*w00 +
					float64(src.Pix[o10+c])*w10 +
					float64(src.Pix[o01+c])*w01 +
					float64(src.Pix[o11+c])*w11
				if val < 0 {
					val = 0
				} else if val > 255 {
					val = 255
				}
				dst.Pix[do+c] = uint8(val + 0.5)
			}
			dst.Pix[do+3] = 255
		}
	}
	return dst
}

// EncodeJPEGForVLM 将裁剪后的字幕图像压缩为适合发给视觉大模型的 JPEG 字节流
func EncodeJPEGForVLM(img *image.RGBA, maxWidth int, quality int) ([]byte, error) {
	if img == nil {
		return nil, fmt.Errorf("待编码图像为空")
	}
	if quality <= 0 || quality > 100 {
		quality = 82
	}
	resized := ResizeImageMaxWidth(img, maxWidth)
	var buf bytes.Buffer
	if err := jpeg.Encode(&buf, resized, &jpeg.Options{Quality: quality}); err != nil {
		return nil, fmt.Errorf("编码 JPEG 失败: %w", err)
	}
	return buf.Bytes(), nil
}
