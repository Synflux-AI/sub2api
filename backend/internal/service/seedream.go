package service

import (
	"bytes"
	"context"
	"fmt"
	"net/http"
	"net/http/httptrace"
	"strconv"
	"strings"
	"sync/atomic"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/pkg/logger"
	"github.com/gin-gonic/gin"
	"github.com/tidwall/gjson"
	"github.com/tidwall/sjson"
	"go.uber.org/zap"
)

const (
	// SeedreamEndpointImagesGenerations 是方舟原生同步生图入口（POST /api/v3/images/generations）。
	SeedreamEndpointImagesGenerations GrokMediaEndpoint = "seedream_images_generations"
	// OpenAIEndpointCapabilitySeedreamImages 标识可承接方舟原生生图的账号能力。
	OpenAIEndpointCapabilitySeedreamImages OpenAIEndpointCapability = "seedream_images"

	// SeedreamDefaultPixels 是请求与响应都没有可用尺寸时的计价像素数（上游默认 2K 正方形）。
	SeedreamDefaultPixels int64 = 2048 * 2048
)

// seedreamUpstreamRequestIDHeaders 是上游可能返回的请求号响应头（对账用），按顺序取第一个非空值。
var seedreamUpstreamRequestIDHeaders = []string{"X-Request-Id", "X-Tt-Logid", "X-Oneapi-Request-Id"}

// IsSeedream 报告 endpoint 是否为方舟原生生图入口。
func (e GrokMediaEndpoint) IsSeedream() bool {
	return e == SeedreamEndpointImagesGenerations
}

// SeedreamRequestInfo 是方舟生图请求中参与路由、审核与计费的字段。
type SeedreamRequestInfo struct {
	Model           string
	Prompt          string
	ReferenceCount  int
	ReferenceImages []string
	// Size 为客户端原样传入的尺寸（预设或 宽x高）。
	Size string
	// Layer 标记拆层请求（layer_decomposition=true）。
	Layer bool
	// TextRecognition 标记拆层的文字识别（layer_decomposition_options.text_recognition=true）。
	TextRecognition bool
}

// SeedreamUsage 是一次方舟生图请求的计费口径。
type SeedreamUsage struct {
	ReferenceCount int
	Layer          bool
	Outputs        []SeedreamOutputImage
	// SizeSource 为 output（全部来自响应 size）/ input（有图片退回请求 size）/ default（有图片用默认像素）。
	SizeSource string
}

// ParseSeedreamRequest 解析方舟生图请求体。
func ParseSeedreamRequest(body []byte) (SeedreamRequestInfo, error) {
	var info SeedreamRequestInfo
	if !gjson.ValidBytes(body) || !gjson.ParseBytes(body).IsObject() {
		return info, fmt.Errorf("request body must be a JSON object")
	}
	model := gjson.GetBytes(body, "model")
	if model.Type != gjson.String || strings.TrimSpace(model.String()) == "" {
		return info, fmt.Errorf("model is required")
	}
	prompt := gjson.GetBytes(body, "prompt")
	if prompt.Type != gjson.String || strings.TrimSpace(prompt.String()) == "" {
		return info, fmt.Errorf("prompt is required")
	}
	// 一期只支持同步出图：流式响应是 SSE，无法按 data[] 计张，放行会导致出图不计费。
	if gjson.GetBytes(body, "stream").Bool() {
		return info, fmt.Errorf("stream is not supported; use synchronous image generation")
	}
	info.Model = strings.TrimSpace(model.String())
	info.Prompt = prompt.String()
	info.ReferenceImages = seedreamReferenceImages(gjson.GetBytes(body, "image"))
	info.ReferenceCount = len(info.ReferenceImages)
	info.Size = strings.TrimSpace(gjson.GetBytes(body, "size").String())
	info.Layer = gjson.GetBytes(body, "layer_decomposition").Bool()
	info.TextRecognition = gjson.GetBytes(body, "layer_decomposition_options.text_recognition").Bool()
	return info, nil
}

// seedreamReferenceImages 返回 image 字段中的非空参考图（字符串 = 1 张，数组 = 非空项）。
func seedreamReferenceImages(image gjson.Result) []string {
	var out []string
	switch {
	case image.Type == gjson.String:
		if v := strings.TrimSpace(image.String()); v != "" {
			out = append(out, v)
		}
	case image.IsArray():
		for _, item := range image.Array() {
			if item.Type != gjson.String {
				continue
			}
			if v := strings.TrimSpace(item.String()); v != "" {
				out = append(out, v)
			}
		}
	}
	return out
}

// GrokMediaInfo 转为媒体通用请求信息（内容审核、日志）。
func (r SeedreamRequestInfo) GrokMediaInfo() GrokMediaRequestInfo {
	return GrokMediaRequestInfo{
		Model:          r.Model,
		Prompt:         r.Prompt,
		N:              1,
		Size:           r.Size,
		InputImageURLs: append([]string(nil), r.ReferenceImages...),
	}
}

// SeedreamRequestedPixels 把请求 size 换算成像素总数：预设 1K/1.5K/2K/3K/4K 为对应边长的正方形，
// 宽x高 按乘积。未传或无法解析时返回 false。
func SeedreamRequestedPixels(size string) (int64, bool) {
	switch strings.ToLower(strings.TrimSpace(size)) {
	case "1k":
		return 1024 * 1024, true
	case "1.5k":
		return 1536 * 1536, true
	case "2k":
		return 2048 * 2048, true
	case "3k":
		return 3072 * 3072, true
	case "4k":
		return 4096 * 4096, true
	}
	w, h, ok := parseSeedreamDimensions(size)
	if !ok {
		return 0, false
	}
	return int64(w) * int64(h), true
}

func parseSeedreamDimensions(size string) (int, int, bool) {
	parts := strings.Split(strings.ToLower(strings.TrimSpace(size)), "x")
	if len(parts) != 2 {
		return 0, 0, false
	}
	w, errW := strconv.Atoi(strings.TrimSpace(parts[0]))
	h, errH := strconv.Atoi(strings.TrimSpace(parts[1]))
	if errW != nil || errH != nil || w <= 0 || h <= 0 || w > 1<<16 || h > 1<<16 {
		return 0, 0, false
	}
	return w, h, true
}

// ParseSeedreamResponseOutputs 解析响应 data[]：只计有 url 或 b64_json 的项，尺寸取该项 size。
// 尺寸缺失时依次退回请求 size、SeedreamDefaultPixels，返回值的 source 取最差来源。
func ParseSeedreamResponseOutputs(body []byte, layer bool, requestSize string) ([]SeedreamOutputImage, string) {
	data := gjson.GetBytes(body, "data")
	if !data.IsArray() {
		return nil, ""
	}
	requestedPixels, requestedOK := SeedreamRequestedPixels(requestSize)
	source := ImageSizeSourceOutput
	var outputs []SeedreamOutputImage
	for _, item := range data.Array() {
		if strings.TrimSpace(item.Get("url").String()) == "" && strings.TrimSpace(item.Get("b64_json").String()) == "" {
			continue
		}
		output := SeedreamOutputImage{Layer: layer}
		if w, h, ok := parseSeedreamDimensions(item.Get("size").String()); ok {
			output.Width, output.Height = w, h
		} else if requestedOK {
			output.Pixels = requestedPixels
			if source == ImageSizeSourceOutput {
				source = ImageSizeSourceInput
			}
		} else {
			output.Pixels = SeedreamDefaultPixels
			source = ImageSizeSourceDefault
		}
		outputs = append(outputs, output)
	}
	if len(outputs) == 0 {
		return nil, ""
	}
	return outputs, source
}

// buildSeedreamURL 兼容源站、代理前缀与完整 /api/v3 三种 base_url 写法。
func buildSeedreamURL(base string) string {
	base = strings.TrimRight(base, "/")
	if !strings.HasSuffix(base, "/api/v3") && !strings.HasSuffix(base, "/v3") {
		base += "/api/v3"
	}
	return base + "/images/generations"
}

// seedreamStatusFailsOver 报告上游明确拒绝、可安全换号的状态码：鉴权失败与限流都发生在出图前。
func seedreamStatusFailsOver(status int) bool {
	return status == http.StatusUnauthorized || status == http.StatusForbidden || status == http.StatusTooManyRequests
}

// seedreamTransportFailsOver 报告传输错误能否换号：只有请求未写出（或明确不可达）时才换，
// 写出后的超时 / 断连可能已在上游出图扣费，不换号以免双重扣费。
func seedreamTransportFailsOver(ctx context.Context, err error, wroteRequest bool) bool {
	if err == nil || isClientCanceledTransportError(ctx, err) || (ctx != nil && ctx.Err() != nil) {
		return false
	}
	if !wroteRequest {
		return true
	}
	return classifyUpstreamTransportError(err) != upstreamTransportTransient
}

// ForwardSeedream 原样透传方舟生图请求，只改写 model；响应 model 改回 clientModel。
func (s *OpenAIGatewayService) ForwardSeedream(ctx context.Context, c *gin.Context, account *Account, body []byte, clientModel string) (*OpenAIForwardResult, error) {
	if !account.SupportsOpenAIEndpointCapability(OpenAIEndpointCapabilitySeedreamImages) {
		return nil, fmt.Errorf("seedream requires a volcengine API key account with a base URL")
	}
	info, err := ParseSeedreamRequest(body)
	if err != nil {
		return nil, &GrokMediaInputValidationError{Reason: err.Error()}
	}
	base, err := s.validateUpstreamBaseURL(account.GetCredential("base_url"))
	if err != nil {
		return nil, err
	}
	token := strings.TrimSpace(account.GetCredential("api_key"))
	if token == "" {
		return nil, fmt.Errorf("seedream account missing api_key")
	}
	upstreamModel := account.GetMappedModel(info.Model)
	if upstreamModel != info.Model {
		if body, err = sjson.SetBytes(body, "model", upstreamModel); err != nil {
			return nil, err
		}
	}
	clientModel = strings.TrimSpace(clientModel)
	if clientModel == "" {
		clientModel = info.Model
	}

	var wrote atomic.Bool
	traceCtx := httptrace.WithClientTrace(WithHTTPUpstreamProfile(ctx, HTTPUpstreamProfileSeedream), &httptrace.ClientTrace{
		WroteRequest: func(httptrace.WroteRequestInfo) { wrote.Store(true) },
	})
	req, err := http.NewRequestWithContext(traceCtx, http.MethodPost, buildSeedreamURL(base), bytes.NewReader(body))
	if err != nil {
		return nil, err
	}
	req.Header.Set("Authorization", "Bearer "+token)
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/json")
	if c != nil && c.Request != nil {
		if key := strings.TrimSpace(c.GetHeader("Idempotency-Key")); key != "" {
			req.Header.Set("Idempotency-Key", key)
		}
	}
	account.ApplyHeaderOverrides(req.Context(), req.Header)
	proxy := ""
	if account.ProxyID != nil && account.Proxy != nil {
		proxy = account.Proxy.URL()
	}

	started := time.Now()
	resp, err := s.httpUpstream.Do(req, proxy, account.ID, account.Concurrency)
	SetOpsLatencyMs(c, OpsUpstreamLatencyMsKey, time.Since(started).Milliseconds())
	recordPayloadCaptureUpstreamHeaders(c, account.ID, resp)
	if err != nil {
		if seedreamTransportFailsOver(ctx, err, wrote.Load()) {
			return nil, &UpstreamFailoverError{StatusCode: http.StatusBadGateway, ResponseBody: openAITransportFailoverBody, SyntheticStatus: true}
		}
		return nil, fmt.Errorf("seedream upstream request failed: %w", err)
	}
	defer func() { _ = resp.Body.Close() }()
	responseBody, err := ReadUpstreamResponseBody(resp.Body, s.cfg, c, openAITooLargeError)
	if err != nil {
		return nil, fmt.Errorf("seedream upstream response read failed: %w", err)
	}
	if seedreamStatusFailsOver(resp.StatusCode) {
		setOpsUpstreamError(c, resp.StatusCode, "seedream upstream rejected request", "")
		return nil, &UpstreamFailoverError{StatusCode: resp.StatusCode, ResponseBody: responseBody, ResponseHeaders: resp.Header.Clone()}
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		// 参数错误与 5xx 原样返回，不换号：5xx 时上游可能已出图扣费。
		writeGrokMediaResponse(c, resp, responseBody, s.responseHeaderFilter)
		return nil, fmt.Errorf("seedream upstream status %d", resp.StatusCode)
	}

	if gjson.GetBytes(responseBody, "model").Exists() {
		if rewritten, rewriteErr := sjson.SetBytes(responseBody, "model", clientModel); rewriteErr == nil {
			responseBody = rewritten
		}
	}
	outputs, sizeSource := ParseSeedreamResponseOutputs(responseBody, info.Layer, info.Size)
	result := &OpenAIForwardResult{
		Model:           info.Model,
		BillingModel:    info.Model,
		UpstreamModel:   upstreamModel,
		Duration:        time.Since(started),
		ResponseHeaders: resp.Header.Clone(),
		ImageCount:      len(outputs),
		ImageEndpoint:   true,
		Seedream: &SeedreamUsage{
			ReferenceCount: info.ReferenceCount,
			Layer:          info.Layer,
			Outputs:        outputs,
			SizeSource:     sizeSource,
		},
	}
	if len(outputs) == 0 {
		logger.L().Warn("seedream.upstream_returned_no_images",
			zap.Int64("account_id", account.ID),
			zap.String("model", info.Model),
			zap.String("upstream_request_id", seedreamUpstreamRequestID(resp.Header)),
		)
	}
	writeGrokMediaResponse(c, resp, responseBody, s.responseHeaderFilter)
	return result, nil
}

func seedreamUpstreamRequestID(header http.Header) string {
	for _, name := range seedreamUpstreamRequestIDHeaders {
		if v := strings.TrimSpace(header.Get(name)); v != "" {
			return v
		}
	}
	return ""
}
