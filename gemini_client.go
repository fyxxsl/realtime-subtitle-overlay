package main

import (
	"bufio"
	"bytes"
	"container/list"
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"log"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"time"
)

const (
	DefaultVisionModel = "gemini-3.8-flash"
	geminiSSEEndpoint  = "https://generativelanguage.googleapis.com/v1beta/models/%s:streamGenerateContent?alt=sse&key=%s"
)

// ModelOption 前端下拉框可选的 Gemini 视觉模型列表（均来自 model.txt）
type ModelOption struct {
	ID          string `json:"id"`
	Name        string `json:"name"`
	Description string `json:"description"`
}

// PresetVisionModels 返回推荐的 Gemini 视觉大模型选项
func PresetVisionModels() []ModelOption {
	return []ModelOption{
		{ID: "gemini-3.8-flash", Name: "Gemini 3.8 Flash（默认推荐）", Description: "速度与准确率最均衡"},
		{ID: "gemini-3.5-flash-lite", Name: "Gemini 3.5 Flash Lite", Description: "极速轻量 · 低延迟低成本"},
		{ID: "gemini-3.1-flash-lite", Name: "Gemini 3.1 Flash Lite", Description: "极速轻量 · 更低成本"},
		{ID: "gemini-2.5-flash-lite", Name: "Gemini 2.5 Flash Lite", Description: "极低价 · 可彻底关闭思考"},
		{ID: "gemini-flash-latest", Name: "Gemini Flash Latest", Description: "官方最新 Flash"},
		{ID: "gemini-flash-lite-latest", Name: "Gemini Flash-Lite Latest", Description: "官方最新 Flash-Lite"},
		{ID: "gemini-2.5-flash", Name: "Gemini 2.5 Flash", Description: "经典稳定多模态"},
		{ID: "gemini-4-hydrogen", Name: "Gemini 4 Hydrogen", Description: "4代轻量 · 最低思考档 LOW"},
	}
}

// DialogueTurn 保存最近几轮对话历史，提升人称与上下文连贯性
type DialogueTurn struct {
	Source string
	Target string
}

// TranslateRequest 表示单次视觉翻译请求参数
type TranslateRequest struct {
	APIKey         string
	Model          string
	ProxyURL       string
	SceneMode      string
	ImageJPEG      []byte
	SourceLang     string
	TargetLang     string
	Bilingual      bool
	FastNoThinking bool
	Glossary       string
	LastSource     string
	LastTarget     string
	History        []DialogueTurn
}

// TranslateResult 表示单次视觉翻译结果
type TranslateResult struct {
	Status string `json:"status"` // "ok" | "none" | "same"
	Source string `json:"source"`
	Target string `json:"target"`
}

// CachedTranslation 缓存条目
type CachedTranslation struct {
	DHash  uint64
	Key    string
	Result TranslateResult
}

// TranslationCache 线程安全 LRU 缓存，支持精确键和感知哈希近似查找
type TranslationCache struct {
	mu       sync.Mutex
	capacity int
	ll       *list.List
	items    map[string]*list.Element
}

// NewTranslationCache 创建一个指定容量的 LRU 缓存
func NewTranslationCache(capacity int) *TranslationCache {
	if capacity <= 0 {
		capacity = 200
	}
	return &TranslationCache{
		capacity: capacity,
		ll:       list.New(),
		items:    make(map[string]*list.Element, capacity),
	}
}

// Clear 清空缓存
func (c *TranslationCache) Clear() {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.ll.Init()
	c.items = make(map[string]*list.Element, c.capacity)
}

// Put 写入或更新缓存
func (c *TranslationCache) Put(key string, dhash uint64, res TranslateResult) {
	if key == "" || res.Status != "ok" || strings.TrimSpace(res.Target) == "" {
		return
	}
	c.mu.Lock()
	defer c.mu.Unlock()

	if elem, exists := c.items[key]; exists {
		c.ll.MoveToFront(elem)
		entry := elem.Value.(*CachedTranslation)
		entry.DHash = dhash
		entry.Result = res
		return
	}

	entry := &CachedTranslation{
		DHash:  dhash,
		Key:    key,
		Result: res,
	}
	elem := c.ll.PushFront(entry)
	c.items[key] = elem

	for c.ll.Len() > c.capacity {
		oldest := c.ll.Back()
		if oldest == nil {
			break
		}
		c.ll.Remove(oldest)
		oldEntry := oldest.Value.(*CachedTranslation)
		delete(c.items, oldEntry.Key)
	}
}

// FindByDHash 在同一配置前缀下按感知哈希近似查找（汉明距离 <= maxDist）
func (c *TranslationCache) FindByDHash(configScope string, dhash uint64, maxDist int) (TranslateResult, bool) {
	if dhash == 0 {
		return TranslateResult{}, false
	}
	c.mu.Lock()
	defer c.mu.Unlock()

	var bestElem *list.Element
	bestDist := maxDist + 1
	for elem := c.ll.Front(); elem != nil; elem = elem.Next() {
		entry := elem.Value.(*CachedTranslation)
		if !strings.HasPrefix(entry.Key, configScope+"|") {
			continue
		}
		dist := HammingDistance(entry.DHash, dhash)
		if dist <= maxDist && dist < bestDist {
			bestDist = dist
			bestElem = elem
			if dist == 0 {
				break
			}
		}
	}
	if bestElem != nil {
		c.ll.MoveToFront(bestElem)
		return bestElem.Value.(*CachedTranslation).Result, true
	}
	return TranslateResult{}, false
}

// StreamParser 增量解析模型输出（支持 NONE / SAME 及双语 T:/S: 跨分片流式分离）
type StreamParser struct {
	bilingual     bool
	onTargetDelta func(string)
	onSourceDelta func(string)

	stage       int // 0=head, 1=target, 2=source, 3=doneStatus
	headBuf     string
	lineHold    string
	fullTarget  strings.Builder
	fullSource  strings.Builder
	status      string
	sawSourceAt bool
}

const (
	parserStageHead = iota
	parserStageTarget
	parserStageSource
	parserStageDoneStatus
)

// NewStreamParser 创建流式解析器
func NewStreamParser(bilingual bool, onTargetDelta, onSourceDelta func(string)) *StreamParser {
	return &StreamParser{
		bilingual:     bilingual,
		onTargetDelta: onTargetDelta,
		onSourceDelta: onSourceDelta,
		stage:         parserStageHead,
		status:        "ok",
	}
}

func (p *StreamParser) emitTarget(s string) {
	if s == "" {
		return
	}
	p.fullTarget.WriteString(s)
	if p.onTargetDelta != nil {
		p.onTargetDelta(s)
	}
}

func (p *StreamParser) emitSource(s string) {
	if s == "" {
		return
	}
	p.fullSource.WriteString(s)
	if p.onSourceDelta != nil {
		p.onSourceDelta(s)
	}
}

// Feed 输入一段 SSE 增量文本并实时回调译文/原文片段
func (p *StreamParser) Feed(delta string) {
	if delta == "" || p.stage == parserStageDoneStatus {
		return
	}

	if p.stage == parserStageHead {
		p.headBuf += delta
		p.processHead(false)
		return
	}
	if p.stage == parserStageTarget {
		p.processTarget(delta)
		return
	}
	if p.stage == parserStageSource {
		p.emitSource(delta)
	}
}

func (p *StreamParser) processHead(eof bool) {
	trimmed := strings.TrimLeft(p.headBuf, " \t\r\n")
	if trimmed == "" {
		if eof {
			p.status = "none"
			p.stage = parserStageDoneStatus
		}
		return
	}
	p.headBuf = trimmed
	upper := strings.ToUpper(trimmed)

	// 检测是否为 NONE 或 SAME 特殊响应
	if strings.HasPrefix("NONE", upper) || strings.HasPrefix("SAME", upper) {
		if !eof && len(upper) < 4 {
			return
		}
	}
	if upper == "NONE" || (strings.HasPrefix(upper, "NONE") && (eof || isBoundaryChar(trimmed[4]))) {
		p.status = "none"
		p.stage = parserStageDoneStatus
		return
	}
	if upper == "SAME" || (strings.HasPrefix(upper, "SAME") && (eof || isBoundaryChar(trimmed[4]))) {
		p.status = "same"
		p.stage = parserStageDoneStatus
		return
	}

	if !p.bilingual {
		p.stage = parserStageTarget
		rest := p.headBuf
		p.headBuf = ""
		p.processTarget(rest)
		return
	}

	// 双语模式：等待判断首行前缀 T: 或 S:
	if !eof && len(trimmed) < 2 && (upper == "T" || upper == "S") {
		return
	}

	if strings.HasPrefix(upper, "T:") {
		rest := strings.TrimLeft(trimmed[2:], " ")
		p.headBuf = ""
		p.stage = parserStageTarget
		p.processTarget(rest)
		return
	}
	if strings.HasPrefix(upper, "S:") {
		rest := strings.TrimLeft(trimmed[2:], " ")
		p.headBuf = ""
		p.stage = parserStageSource
		p.sawSourceAt = true
		p.emitSource(rest)
		return
	}

	// 模型未输出前缀时，容错当作译文流式展示
	p.headBuf = ""
	p.stage = parserStageTarget
	p.processTarget(trimmed)
}

func isBoundaryChar(b byte) bool {
	return b == '\n' || b == '\r' || b == ' ' || b == '\t' || b == '.' || b == '!'
}

func (p *StreamParser) processTarget(chunk string) {
	if chunk == "" {
		return
	}
	if !p.bilingual {
		p.emitTarget(chunk)
		return
	}

	combined := p.lineHold + chunk
	p.lineHold = ""

	for len(combined) > 0 {
		if p.stage == parserStageSource {
			p.emitSource(combined)
			return
		}

		// 若当前就在换行判定缓冲区，优先检查是否构成 \nS: 或 \r\nS:
		nlIdx := strings.IndexByte(combined, '\n')
		if nlIdx < 0 {
			// 没有换行，可以直接安全吐出（但如果开头正好在等 \n 后面的 S: 判定则保留在 lineHold）
			if strings.HasPrefix(combined, "\n") {
				p.lineHold = combined
				if !p.tryResolveLineHold(false) {
					return
				}
				combined = ""
				continue
			}
			p.emitTarget(combined)
			return
		}

		// 先吐出换行符之前的部分
		if nlIdx > 0 {
			prefix := strings.TrimSuffix(combined[:nlIdx], "\r")
			if prefix != "" {
				p.emitTarget(prefix)
			}
			// 保留 \r\n 或 \n 到换行判定
			if nlIdx > 0 && combined[nlIdx-1] == '\r' {
				combined = "\r" + combined[nlIdx:]
			} else {
				combined = combined[nlIdx:]
			}
		}

		p.lineHold = combined
		combined = ""
		if !p.tryResolveLineHold(false) {
			return
		}
	}
}

func (p *StreamParser) tryResolveLineHold(eof bool) bool {
	if p.lineHold == "" {
		return true
	}

	// 跳过前面的 \r\n
	nlLen := 0
	if strings.HasPrefix(p.lineHold, "\r\n") {
		nlLen = 2
	} else if strings.HasPrefix(p.lineHold, "\n") {
		nlLen = 1
	} else {
		p.emitTarget(p.lineHold)
		p.lineHold = ""
		return true
	}

	afterNL := p.lineHold[nlLen:]
	// 跳过换行后可能的空格或重复空行
	trimmedAfter := strings.TrimLeft(afterNL, " \t\r\n")
	if trimmedAfter == "" {
		if eof {
			p.lineHold = ""
			return true
		}
		return false
	}

	upperAfter := strings.ToUpper(trimmedAfter)
	if !eof && len(trimmedAfter) < 2 && upperAfter == "S" {
		return false
	}

	if strings.HasPrefix(upperAfter, "S:") && !p.sawSourceAt {
		p.sawSourceAt = true
		p.stage = parserStageSource
		rest := strings.TrimLeft(trimmedAfter[2:], " ")
		p.lineHold = ""
		p.emitSource(rest)
		return false
	}

	// 如果后面还有第二个换行，先吐到第二个换行之前，继续循环判定下一个换行
	if nextNL := strings.IndexByte(afterNL, '\n'); nextNL >= 0 {
		p.emitTarget(p.lineHold[:nlLen] + afterNL[:nextNL])
		p.lineHold = afterNL[nextNL:]
		return p.tryResolveLineHold(eof)
	}

	p.emitTarget(p.lineHold)
	p.lineHold = ""
	return true
}

// Finalize 结束流并得出最终规整结果
func (p *StreamParser) Finalize() TranslateResult {
	if p.stage == parserStageHead {
		p.processHead(true)
	}
	if p.stage == parserStageTarget && p.lineHold != "" {
		p.tryResolveLineHold(true)
	}

	if p.status == "none" || p.status == "same" {
		return TranslateResult{Status: p.status}
	}

	tgt := strings.TrimSpace(p.fullTarget.String())
	src := strings.TrimSpace(p.fullSource.String())

	upperTgt := strings.ToUpper(tgt)
	if upperTgt == "NONE" {
		return TranslateResult{Status: "none"}
	}
	if upperTgt == "SAME" {
		return TranslateResult{Status: "same"}
	}
	if tgt == "" && src == "" {
		return TranslateResult{Status: "none"}
	}
	return TranslateResult{
		Status: "ok",
		Source: src,
		Target: tgt,
	}
}

type thinkingStrategy int

const (
	thinkingOmit thinkingStrategy = iota
	thinkingBudgetZero
	thinkingLevelMinimal
	thinkingLevelLow
)

func (s thinkingStrategy) String() string {
	switch s {
	case thinkingBudgetZero:
		return "thinkingBudget=0"
	case thinkingLevelMinimal:
		return "thinkingLevel=MINIMAL"
	case thinkingLevelLow:
		return "thinkingLevel=LOW"
	default:
		return "omit"
	}
}

func buildThinkingConfig(strategy thinkingStrategy) *geminiThinkingConfig {
	switch strategy {
	case thinkingBudgetZero:
		zero := 0
		return &geminiThinkingConfig{ThinkingBudget: &zero}
	case thinkingLevelMinimal:
		return &geminiThinkingConfig{ThinkingLevel: "MINIMAL"}
	case thinkingLevelLow:
		return &geminiThinkingConfig{ThinkingLevel: "LOW"}
	default:
		return nil
	}
}

func candidateThinkingStrategies(model string) []thinkingStrategy {
	lower := strings.ToLower(strings.TrimSpace(model))
	switch {
	case strings.HasPrefix(lower, "gemini-4"):
		// Gemini 4 原生推理架构不支持 thinkingBudget=0 或 MINIMAL，官方最低档为 LOW
		return []thinkingStrategy{thinkingLevelLow, thinkingOmit}
	case strings.HasPrefix(lower, "gemini-3"):
		// Gemini 3 使用 thinkingLevel，优先尝试 MINIMAL，不支持时降级到 LOW
		return []thinkingStrategy{thinkingLevelMinimal, thinkingLevelLow, thinkingOmit}
	case strings.HasPrefix(lower, "gemini-2.5"):
		// Gemini 2.5 支持 thinkingBudget=0 彻底关闭思考
		return []thinkingStrategy{thinkingBudgetZero, thinkingLevelLow, thinkingOmit}
	default:
		return []thinkingStrategy{thinkingBudgetZero, thinkingLevelMinimal, thinkingLevelLow, thinkingOmit}
	}
}

// GeminiVisionClient 封装 Gemini SSE 流式视觉翻译调用
type GeminiVisionClient struct {
	mu               sync.Mutex
	resolvedThinking map[string]thinkingStrategy
	endpointFormat   string
}

// NewGeminiVisionClient 创建 Gemini 视觉翻译客户端
func NewGeminiVisionClient() *GeminiVisionClient {
	return &GeminiVisionClient{
		resolvedThinking: make(map[string]thinkingStrategy),
		endpointFormat:   geminiSSEEndpoint,
	}
}

func normalizeModelName(model string) string {
	m := strings.TrimSpace(model)
	m = strings.TrimPrefix(m, "models/")
	if m == "" {
		return DefaultVisionModel
	}
	return m
}

func buildHTTPClient(proxyURL string) (*http.Client, error) {
	transport := http.DefaultTransport.(*http.Transport).Clone()
	proxyURL = strings.TrimSpace(proxyURL)
	if proxyURL != "" {
		u, err := url.Parse(proxyURL)
		if err != nil {
			return nil, fmt.Errorf("代理地址格式无效: %w", err)
		}
		transport.Proxy = http.ProxyURL(u)
	} else {
		transport.Proxy = http.ProxyFromEnvironment
	}
	return &http.Client{
		Transport: transport,
		Timeout:   45 * time.Second,
	}, nil
}

type geminiGenerateRequest struct {
	SystemInstruction *geminiContent         `json:"systemInstruction,omitempty"`
	Contents          []geminiContent        `json:"contents"`
	GenerationConfig  geminiGenerationConfig `json:"generationConfig"`
}

type geminiContent struct {
	Role  string       `json:"role,omitempty"`
	Parts []geminiPart `json:"parts"`
}

type geminiPart struct {
	Text       string            `json:"text,omitempty"`
	InlineData *geminiInlineData `json:"inlineData,omitempty"`
}

type geminiInlineData struct {
	MimeType string `json:"mimeType"`
	Data     string `json:"data"`
}

type geminiGenerationConfig struct {
	Temperature     float64               `json:"temperature"`
	MaxOutputTokens int                   `json:"maxOutputTokens,omitempty"`
	ThinkingConfig  *geminiThinkingConfig `json:"thinkingConfig,omitempty"`
}

type geminiThinkingConfig struct {
	ThinkingBudget *int   `json:"thinkingBudget,omitempty"`
	ThinkingLevel  string `json:"thinkingLevel,omitempty"`
}

type geminiSSEResponse struct {
	Candidates []struct {
		Content *struct {
			Parts []struct {
				Text string `json:"text"`
			} `json:"parts"`
		} `json:"content"`
	} `json:"candidates"`
	Error *struct {
		Code    int    `json:"code"`
		Message string `json:"message"`
		Status  string `json:"status"`
	} `json:"error"`
}

func buildSystemPrompt(req TranslateRequest) string {
	var sb strings.Builder
	sb.WriteString("你是一位精通 3A 游戏、日文 JRPG、Galgame 以及网络游戏聊天本地化的实时视觉翻译专家。\n")
	sb.WriteString("任务：这张图片是用户在游戏中手动框选出来的字幕/聊天对话区域，请直接识别并翻译区域内所有可读文本。\n")
	sb.WriteString("严格规则：\n")
	sb.WriteString("1. 区域内出现的任何可读对话或文本都需要翻译，包括：角色对话、旁白、剧情字幕、选项文本、NPC 台词、网游玩家聊天/交易消息、系统公告。\n")
	sb.WriteString("2. 仅忽略与文本无关的纯装饰元素（如 HP/MP/EXP 数字条、滚动条、纯频道图标）；如果有说话人或频道前缀（如 `[Notice]`、`[公告]`、`角色名：`），请在译文中保留。\n")
	sb.WriteString("3. 只有当图片区域里完全没有任何可读文字时，才输出单个词：NONE。只要能看到清晰可读的台词或聊天消息，就绝对不要输出 NONE。\n")
	if req.SceneMode == SceneModeChat {
		sb.WriteString("4. 当前为【滚动聊天框模式】：图中通常有多条玩家或系统消息。请从上到下逐条分行翻译（每条一行）；常见网游缩写如 S>(出售)、B>(求购)、C/O(当前出价)、A/W(一口价)、PMO(私聊报价) 请结合交易语境准确译出。只要底部出现新消息或文字与上一句不同，绝对不要返回 SAME。\n")
	} else if strings.TrimSpace(req.LastSource) != "" || strings.TrimSpace(req.LastTarget) != "" {
		sb.WriteString("4. 只有当截图里的台词与上一句完全一模一样（完全没有新字或新消息出现）时，才输出单个词：SAME。\n")
	}
	sb.WriteString("5. 译文需简洁自然，不要输出多余解释、注释、引号或 Markdown 代码块。\n")

	srcLabel := strings.TrimSpace(req.SourceLang)
	if srcLabel == "" || srcLabel == "auto" {
		srcLabel = "自动识别源语言"
	}
	tgtLabel := strings.TrimSpace(req.TargetLang)
	if tgtLabel == "" {
		tgtLabel = "简体中文"
	}
	sb.WriteString(fmt.Sprintf("6. 源语言：%s；目标翻译语言：%s。\n", srcLabel, tgtLabel))

	if req.Bilingual {
		sb.WriteString("7. 输出格式（译文统一放在 T: 后，原文统一放在 S: 后；若有多条消息则保持分行放在各自段内）：\n")
		sb.WriteString("T:<目标语言译文（可多行）>\n")
		sb.WriteString("S:<画面识别到的原文（可多行）>\n")
	} else {
		sb.WriteString("7. 输出格式：直接输出目标语言译文，不要附加原文或任何前缀。\n")
	}

	if g := strings.TrimSpace(req.Glossary); g != "" {
		sb.WriteString("\n【游戏背景与专有名词术语表】\n")
		sb.WriteString(g)
		sb.WriteString("\n")
	}
	return sb.String()
}

func buildUserPrompt(req TranslateRequest) string {
	var sb strings.Builder
	if len(req.History) > 0 {
		sb.WriteString("最近对话上下文参考（仅作语境衔接，不要重复翻译历史句）：\n")
		start := 0
		if len(req.History) > 5 {
			start = len(req.History) - 5
		}
		for i, h := range req.History[start:] {
			if h.Source != "" && h.Target != "" {
				sb.WriteString(fmt.Sprintf("- 第%d句 原文: %s | 译文: %s\n", i+1, h.Source, h.Target))
			} else if h.Target != "" {
				sb.WriteString(fmt.Sprintf("- 第%d句 译文: %s\n", i+1, h.Target))
			}
		}
	}
	if req.LastSource != "" || req.LastTarget != "" {
		sb.WriteString("上一句当前显示字幕：")
		if req.LastSource != "" {
			sb.WriteString("原文[" + req.LastSource + "] ")
		}
		if req.LastTarget != "" {
			sb.WriteString("译文[" + req.LastTarget + "]")
		}
		sb.WriteString("\n")
	}
	sb.WriteString("请识别并翻译这张最新游戏截图中的对话字幕：")
	return sb.String()
}

// StreamTranslate 调用 Gemini streamGenerateContent SSE 接口流式返回翻译结果
func (c *GeminiVisionClient) StreamTranslate(
	ctx context.Context,
	req TranslateRequest,
	onTargetDelta func(string),
	onSourceDelta func(string),
) (TranslateResult, error) {
	model := normalizeModelName(req.Model)
	apiKey := strings.TrimSpace(req.APIKey)
	if apiKey == "" {
		return TranslateResult{}, fmt.Errorf("未配置 Gemini API Key")
	}
	if len(req.ImageJPEG) == 0 {
		return TranslateResult{}, fmt.Errorf("图像数据为空")
	}

	client, err := buildHTTPClient(req.ProxyURL)
	if err != nil {
		return TranslateResult{}, err
	}

	c.mu.Lock()
	cachedStrategy, hasCached := c.resolvedThinking[model]
	c.mu.Unlock()

	var strategies []thinkingStrategy
	if !req.FastNoThinking {
		strategies = []thinkingStrategy{thinkingOmit}
	} else if hasCached {
		strategies = []thinkingStrategy{cachedStrategy}
	} else {
		strategies = candidateThinkingStrategies(model)
	}

	var lastErr error
	for _, strategy := range strategies {
		res, canFallback, err := c.doStreamRequest(ctx, client, model, apiKey, req, strategy, onTargetDelta, onSourceDelta)
		if err == nil {
			if req.FastNoThinking && !hasCached {
				c.mu.Lock()
				c.resolvedThinking[model] = strategy
				c.mu.Unlock()
			}
			return res, nil
		}
		lastErr = err
		if canFallback && strategy != thinkingOmit {
			log.Printf("Model %s rejected thinking strategy (%s), trying next fallback\n", model, strategy.String())
			continue
		}
		return res, err
	}
	return TranslateResult{}, lastErr
}

func (c *GeminiVisionClient) doStreamRequest(
	ctx context.Context,
	client *http.Client,
	model string,
	apiKey string,
	req TranslateRequest,
	strategy thinkingStrategy,
	onTargetDelta func(string),
	onSourceDelta func(string),
) (TranslateResult, bool, error) {
	genCfg := geminiGenerationConfig{
		Temperature:     0.15,
		MaxOutputTokens: 512,
		ThinkingConfig:  buildThinkingConfig(strategy),
	}

	payload := geminiGenerateRequest{
		SystemInstruction: &geminiContent{
			Parts: []geminiPart{{Text: buildSystemPrompt(req)}},
		},
		Contents: []geminiContent{
			{
				Role: "user",
				Parts: []geminiPart{
					{Text: buildUserPrompt(req)},
					{
						InlineData: &geminiInlineData{
							MimeType: "image/jpeg",
							Data:     base64.StdEncoding.EncodeToString(req.ImageJPEG),
						},
					},
				},
			},
		},
		GenerationConfig: genCfg,
	}

	bodyBytes, err := json.Marshal(payload)
	if err != nil {
		return TranslateResult{}, false, fmt.Errorf("序列化请求失败: %w", err)
	}

	endpointFmt := c.endpointFormat
	if endpointFmt == "" {
		endpointFmt = geminiSSEEndpoint
	}
	endpoint := fmt.Sprintf(endpointFmt, url.PathEscape(model), url.QueryEscape(apiKey))
	httpReq, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, bytes.NewReader(bodyBytes))
	if err != nil {
		return TranslateResult{}, false, fmt.Errorf("构造 HTTP 请求失败: %w", err)
	}
	httpReq.Header.Set("Content-Type", "application/json")
	httpReq.Header.Set("Accept", "text/event-stream")

	resp, err := client.Do(httpReq)
	if err != nil {
		return TranslateResult{}, false, fmt.Errorf("请求 Gemini API 失败: %w", err)
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK {
		errBody, _ := io.ReadAll(io.LimitReader(resp.Body, 4096))
		errMsg := strings.TrimSpace(string(errBody))
		// 只要携带了 thinkingConfig 且收到 400，允许降级到下一个候选策略（如 MINIMAL -> LOW -> omit）
		if resp.StatusCode == http.StatusBadRequest && strategy != thinkingOmit {
			return TranslateResult{}, true, fmt.Errorf("HTTP 400 (%s rejected): %s", strategy.String(), errMsg)
		}
		return TranslateResult{}, false, fmt.Errorf("Gemini API 返回 HTTP %d: %s", resp.StatusCode, extractAPIErrorMessage(errMsg))
	}

	parser := NewStreamParser(req.Bilingual, onTargetDelta, onSourceDelta)
	scanner := bufio.NewScanner(resp.Body)
	scanner.Buffer(make([]byte, 0, 64*1024), 2*1024*1024)

	var dataLines []string
	flushEvent := func() error {
		if len(dataLines) == 0 {
			return nil
		}
		raw := strings.TrimSpace(strings.Join(dataLines, "\n"))
		dataLines = dataLines[:0]
		if raw == "" || raw == "[DONE]" {
			return nil
		}
		var sseMsg geminiSSEResponse
		if err := json.Unmarshal([]byte(raw), &sseMsg); err != nil {
			return nil
		}
		if sseMsg.Error != nil {
			return fmt.Errorf("Gemini 流式响应错误 (%d): %s", sseMsg.Error.Code, sseMsg.Error.Message)
		}
		for _, cand := range sseMsg.Candidates {
			if cand.Content == nil {
				continue
			}
			for _, part := range cand.Content.Parts {
				if part.Text != "" {
					parser.Feed(part.Text)
				}
			}
		}
		return nil
	}

	for scanner.Scan() {
		select {
		case <-ctx.Done():
			return TranslateResult{}, false, ctx.Err()
		default:
		}

		line := scanner.Text()
		if line == "" {
			if err := flushEvent(); err != nil {
				return TranslateResult{}, false, err
			}
			continue
		}
		if strings.HasPrefix(line, "data:") {
			dataLines = append(dataLines, strings.TrimSpace(strings.TrimPrefix(line, "data:")))
		}
	}
	if err := scanner.Err(); err != nil {
		if ctx.Err() != nil {
			return TranslateResult{}, false, ctx.Err()
		}
		return TranslateResult{}, false, fmt.Errorf("读取 Gemini SSE 流失败: %w", err)
	}
	if err := flushEvent(); err != nil {
		return TranslateResult{}, false, err
	}

	return parser.Finalize(), false, nil
}

func extractAPIErrorMessage(raw string) string {
	var parsed struct {
		Error struct {
			Message string `json:"message"`
		} `json:"error"`
	}
	if json.Unmarshal([]byte(raw), &parsed) == nil && parsed.Error.Message != "" {
		return parsed.Error.Message
	}
	if len(raw) > 220 {
		return raw[:220] + "..."
	}
	return raw
}
