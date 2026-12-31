package server

import (
	"bufio"
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"sort"
	"strings"
	"time"

	"github.com/gin-gonic/gin"
)

// externalProxyMiddleware intercepts /api/chat requests where the model name
// matches a configured external provider and proxies to its OpenAI-compatible endpoint.
func externalProxyMiddleware() gin.HandlerFunc {
	return func(c *gin.Context) {
		if c.Request.Method != http.MethodPost {
			c.Next()
			return
		}

		body, err := readRequestBody(c.Request)
		if err != nil {
			c.JSON(http.StatusBadRequest, gin.H{"error": err.Error()})
			c.Abort()
			return
		}

		model, ok := extractModelField(body)
		if !ok {
			c.Next()
			return
		}

		extRef, isExternal := tryParseExternalModel(model)
		if !isExternal {
			c.Next()
			return
		}

		handleExternalChat(c, extRef, body)
		c.Abort()
	}
}

// sniffImageMIME определяет MIME картинки по сигнатуре её base64-данных.
// Провайдеры (proxyapi) ждут data-URL вида data:image/png;base64,...
func sniffImageMIME(b64 string) string {
	// достаточно первых 32 base64-символов (= 24 байта) для сигнатуры формата
	head := b64
	if len(head) > 32 {
		head = head[:32]
	}
	if i := strings.IndexAny(head, "="); i >= 0 {
		head = head[:i]
	}
	raw, err := base64.StdEncoding.DecodeString(head)
	if err != nil || len(raw) == 0 {
		return "image/png"
	}
	switch ct := http.DetectContentType(raw); ct {
	case "image/jpeg", "image/png", "image/webp", "image/gif":
		return ct
	}
	return "image/png"
}

// openaiChatRequest is the minimal OpenAI chat/completions request structure.
type openaiChatRequest struct {
	Model       string          `json:"model"`
	Messages    []openaiMessage `json:"messages"`
	Stream      bool            `json:"stream"`
	Tools       []openaiTool    `json:"tools,omitempty"` // [voron] function calling
	MaxTokens   *int            `json:"max_tokens,omitempty"`
	Temperature *float64        `json:"temperature,omitempty"`
	// [voron] reasoning effort — AITUNNEL format: {"reasoning": {"effort": "..."}}
	Reasoning map[string]any `json:"reasoning,omitempty"`
	// [voron] reasoning effort — OpenAI native format: reasoning_effort: "medium"
	ReasoningEffort *string `json:"reasoning_effort,omitempty"`
	// [voron] additional tuning parameters passed through as-is
	TopK              *int     `json:"top_k,omitempty"`
	MinP              *float64 `json:"min_p,omitempty"`
	RepetitionPenalty *float64 `json:"repetition_penalty,omitempty"`
	// [voron] ask for the final usage chunk so cached_tokens can be logged
	StreamOptions *struct {
		IncludeUsage bool `json:"include_usage"`
	} `json:"stream_options,omitempty"`
}

// openaiTool mirrors OpenAI's tool definition (Ollama sends the same shape).
type openaiTool struct {
	Type     string          `json:"type"`
	Function json.RawMessage `json:"function"`
}

type openaiInCall struct {
	Index    int    `json:"index"`
	ID       string `json:"id"`
	Type     string `json:"type"`
	Function struct {
		Name      string `json:"name"`
		Arguments string `json:"arguments"`
	} `json:"function"`
}

type openaiMessage struct {
	Role       string          `json:"role"`
	Content    any             `json:"content"`        // string, либо []openaiContentPart при наличии картинок
	Name       string          `json:"name,omitempty"` // [voron] tool results (role=tool)
	ToolCallID string          `json:"tool_call_id,omitempty"`
	ToolCalls  []openaiOutCall `json:"tool_calls,omitempty"` // [voron] assistant tool calls
}

// [voron] content part для vision: текст или data-URL с base64-картинкой.
type openaiContentPart struct {
	Type     string `json:"type"`
	Text     string `json:"text,omitempty"`
	ImageURL *struct {
		URL string `json:"url"`
	} `json:"image_url,omitempty"`
}

type openaiOutCall struct {
	ID       string         `json:"id,omitempty"`
	Type     string         `json:"type"`
	Function map[string]any `json:"function"`
}

// ollamaChatResponse is the Ollama /api/chat streaming response format (one per line).
type ollamaChatResponse struct {
	Model           string            `json:"model"`
	CreatedAt       time.Time         `json:"created_at"`
	Message         ollamaRespMessage `json:"message"`
	Done            bool              `json:"done"`
	DoneReason      string            `json:"done_reason,omitempty"`
	TotalDuration   time.Duration     `json:"total_duration,omitempty"`
	PromptEvalCount int               `json:"prompt_eval_count,omitempty"`
	// [voron] cached prompt tokens (nil = provider did not report it)
	PromptEvalCachedCount *int          `json:"prompt_eval_cached_count,omitempty"`
	EvalCount             int           `json:"eval_count,omitempty"`
	EvalDuration          time.Duration `json:"eval_duration,omitempty"`
}

type ollamaRespMessage struct {
	Role      string          `json:"role"`
	Content   string          `json:"content"`
	Thinking  string          `json:"thinking,omitempty"`   // [voron] рассуждения модели (reasoning)
	ToolCalls []ollamaOutCall `json:"tool_calls,omitempty"` // [voron] tool calling
}

type ollamaOutCall struct {
	ID       string         `json:"id,omitempty"`
	Function map[string]any `json:"function"`
}

// openaiSSEChunk is a single SSE data payload from OpenAI streaming.
type openaiSSEChunk struct {
	Choices []struct {
		Delta struct {
			Role             string         `json:"role"`
			Content          string         `json:"content"`
			ReasoningContent string         `json:"reasoning_content,omitempty"` // [voron] deepseek/qwen thinking
			Reasoning        string         `json:"reasoning,omitempty"`         // [voron] proxyapi/OpenRouter style reasoning
			ToolCalls        []openaiInCall `json:"tool_calls"`                  // [voron] tool calling
		} `json:"delta"`
		FinishReason *string `json:"finish_reason"`
	} `json:"choices"`
	Usage *struct {
		PromptTokens        int `json:"prompt_tokens"`
		CompletionTokens    int `json:"completion_tokens"`
		PromptTokensDetails *struct {
			CachedTokens int `json:"cached_tokens"`
		} `json:"prompt_tokens_details,omitempty"`
		PromptCacheHitTokens int `json:"prompt_cache_hit_tokens,omitempty"` // DeepSeek-style
	} `json:"usage,omitempty"`
}

func handleExternalChat(c *gin.Context, extRef *externalModelRef, body []byte) {
	startTime := time.Now()
	modelDisplay := extRef.Provider.Name + "/" + extRef.ModelID

	// Build OpenAI request from Ollama body
	reqBody, err := buildOpenAIRequest(extRef, body)
	if err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": fmt.Sprintf("external provider: %s", err.Error())})
		return
	}

	// Send to external API (до 2 попыток: known-казус reasoning_effort, см. ниже)
	url := extRef.Provider.BaseURL + "/chat/completions"
	resp, err := postExternalChat(c.Request.Context(), url, extRef.Provider.APIKey, reqBody)
	if err != nil {
		c.JSON(http.StatusBadGateway, gin.H{"error": fmt.Sprintf("external provider unreachable: %s", err.Error())})
		return
	}
	defer func() { closeResponseBody(resp) }()

	// [voron] known казус прокси (gpt-6-luna): /v1/chat/completions с function tools
	// отклоняется, когда reasoning включён по умолчанию. Лечится явным
	// "reasoning_effort":"none" — один раз ретраим.
	if resp.StatusCode == http.StatusBadRequest && containsReasoningTools400(resp) {
		resp.Body.Close()
		slog.Debug("external proxy: retrying with reasoning_effort=none", "model", extRef.ModelID)
		retryBody := withReasoningEffortNone(reqBody)
		if r2, e2 := postExternalChat(c.Request.Context(), url, extRef.Provider.APIKey, retryBody); e2 == nil {
			resp = r2
		}
	}

	if resp.StatusCode != http.StatusOK {
		errBody, _ := io.ReadAll(io.LimitReader(resp.Body, 4096))
		c.JSON(http.StatusBadGateway, gin.H{
			"error": fmt.Sprintf("external provider returned %d: %s", resp.StatusCode, string(errBody)),
		})
		return
	}

	// Stream SSE → Ollama jsonl
	c.Writer.Header().Set("Content-Type", "application/x-ndjson")
	c.Status(http.StatusOK)

	flusher, canFlush := c.Writer.(http.Flusher)
	scanner := bufio.NewScanner(resp.Body)
	scanner.Buffer(make([]byte, 64*1024), 1024*1024)

	var (
		evalCount     int
		promptTokens  int
		cachedTokens  int
		reportedCache bool // [voron] провайдер прислал поле кэша
		finishReason  string
		toolAcc       map[int]*openaiInCall // [voron] накопленные tool_calls по индексу
	)
	toolAcc = make(map[int]*openaiInCall)

	for scanner.Scan() {
		line := strings.TrimSpace(scanner.Text())
		if line == "" {
			continue
		}

		// SSE format: "data: {...}" or "data: [DONE]"
		if !strings.HasPrefix(line, "data:") {
			continue
		}
		data := strings.TrimPrefix(line, "data:")
		data = strings.TrimSpace(data)

		if data == "[DONE]" {
			break
		}

		var chunk openaiSSEChunk
		if err := json.Unmarshal([]byte(data), &chunk); err != nil {
			slog.Debug("external proxy: skipping unparseable chunk", "data", data, "error", err)
			continue
		}

		// Extract content delta (+ reasoning, if the provider sends it)
		var content, thinking string
		for _, choice := range chunk.Choices {
			// [voron] провайдеры отдают рассуждения по-разному: deepseek/qwen —
			// reasoning_content, proxyapi/OpenRouter — reasoning. Берём что есть.
			if choice.Delta.ReasoningContent != "" {
				thinking += choice.Delta.ReasoningContent
			} else if choice.Delta.Reasoning != "" {
				thinking += choice.Delta.Reasoning
			}
			if choice.Delta.Content != "" {
				content = choice.Delta.Content
			}
			for _, tc := range choice.Delta.ToolCalls { // [voron] tool calling
				frag, ok := toolAcc[tc.Index]
				if !ok {
					frag = &openaiInCall{}
					toolAcc[tc.Index] = frag
				}
				frag.ID += tc.ID
				frag.Function.Name += tc.Function.Name
				frag.Function.Arguments += tc.Function.Arguments
			}
			if choice.FinishReason != nil && *choice.FinishReason != "" {
				finishReason = *choice.FinishReason
			}
		}

		if chunk.Usage != nil {
			promptTokens = chunk.Usage.PromptTokens
			cachedTokens = chunk.Usage.PromptCacheHitTokens
			if d := chunk.Usage.PromptTokensDetails; d != nil {
				cachedTokens = max(cachedTokens, d.CachedTokens)
			}
			reportedCache = reportedCache || chunk.Usage.PromptCacheHitTokens > 0 || chunk.Usage.PromptTokensDetails != nil
		}

		if content == "" && thinking == "" {
			continue
		}

		// Emit Ollama-style response line
		evalCount++
		resp := ollamaChatResponse{
			Model:     modelDisplay,
			CreatedAt: time.Now(),
			Message:   ollamaRespMessage{Role: "assistant", Content: content, Thinking: thinking},
			Done:      false,
			EvalCount: evalCount,
		}

		lineBytes, err := json.Marshal(resp)
		if err != nil {
			continue
		}
		c.Writer.Write(lineBytes)
		c.Writer.Write([]byte("\n"))
		if canFlush {
			flusher.Flush()
		}
	}

	// [voron] итоговая строка отправляется после [DONE], чтобы успеть получить usage
	if finishReason == "" {
		finishReason = "stop"
	}
	final := ollamaChatResponse{
		Model:           modelDisplay,
		CreatedAt:       time.Now(),
		Message:         ollamaRespMessage{Role: "assistant"},
		Done:            true,
		DoneReason:      mapFinishReason(finishReason),
		TotalDuration:   time.Since(startTime).Round(time.Millisecond),
		PromptEvalCount: promptTokens,
		EvalCount:       evalCount,
		EvalDuration:    time.Since(startTime).Round(time.Millisecond),
	}
	if reportedCache {
		final.PromptEvalCachedCount = &cachedTokens
	}

	// [voron] tool calls: отдельная строка перед done-чанком
	if len(toolAcc) > 0 {
		if tcLine, mErr := json.Marshal(ollamaChatResponse{
			Model:     modelDisplay,
			CreatedAt: time.Now(),
			Message:   ollamaRespMessage{Role: "assistant", ToolCalls: buildToolCallsOut(toolAcc)},
		}); mErr == nil {
			c.Writer.Write(tcLine)
			c.Writer.Write([]byte("\n"))
			if canFlush {
				flusher.Flush()
			}
		}
	}

	if doneLine, err := json.Marshal(final); err == nil {
		c.Writer.Write(doneLine)
		c.Writer.Write([]byte("\n"))
		if canFlush {
			flusher.Flush()
		}
	}

	// [voron] лог экономии кэша промпта у провайдера
	hitPct := 0.0
	if promptTokens > 0 {
		hitPct = float64(cachedTokens) * 100 / float64(promptTokens)
	}
	slog.Info("external usage",
		"model", modelDisplay,
		"prompt_tokens", promptTokens,
		"cached_tokens", cachedTokens,
		"cache_hit_pct", fmt.Sprintf("%.1f", hitPct),
		"completion_tokens", evalCount,
		"duration", time.Since(startTime).Round(time.Millisecond),
	)

	if !canFlush {
		slog.Debug("external proxy: writer does not support flush")
	}
}

// ollamaInMessage is the subset of api.Message we need for the conversion.
type ollamaInMessage struct {
	Role       string            `json:"role"`
	Content    string            `json:"content"`
	Images     []string          `json:"images,omitempty"` // [voron] base64 (api.ImageData маршалится в base64)
	ToolName   string            `json:"tool_name,omitempty"`
	ToolCallID string            `json:"tool_call_id,omitempty"`
	ToolCalls  []ollamaInOutCall `json:"tool_calls,omitempty"`
}

type ollamaInOutCall struct {
	ID       string         `json:"id"`
	Function map[string]any `json:"function"`
}

// buildOpenAIRequest converts an Ollama /api/chat body into OpenAI chat/completions format.
func buildOpenAIRequest(extRef *externalModelRef, ollamaBody []byte) ([]byte, error) {
	var req struct {
		Model    string            `json:"model"`
		Messages []ollamaInMessage `json:"messages"`
		Tools    []openaiTool      `json:"tools,omitempty"` // [voron] function calling
		Stream   *bool             `json:"stream,omitempty"`
		Options  map[string]any    `json:"options,omitempty"`
		Think    any               `json:"think,omitempty"` // [voron] reasoning: bool or string effort level
	}
	if err := json.Unmarshal(ollamaBody, &req); err != nil {
		return nil, fmt.Errorf("parse request: %w", err)
	}

	openaiReq := openaiChatRequest{
		Model:    extRef.ModelID, // strip provider prefix, send "vendor/model"
		Messages: make([]openaiMessage, 0, len(req.Messages)),
		Stream:   true,
		StreamOptions: &struct {
			IncludeUsage bool `json:"include_usage"`
		}{IncludeUsage: true},
	}

	// [voron] tools passthrough (Ollama и OpenAI используют одинаковый формат)
	openaiReq.Tools = req.Tools

	for _, m := range req.Messages {
		out := openaiMessage{Role: m.Role, Content: m.Content}
		// [voron] vision: картинки уходят как OpenAI content parts — data-URL
		// с base64 (PNG по умолчанию: провайдеры принимают PNG/JPEG/WebP/GIF).
		if len(m.Images) > 0 {
			parts := make([]openaiContentPart, 0, len(m.Images)+1)
			if m.Content != "" {
				parts = append(parts, openaiContentPart{Type: "text", Text: m.Content})
			}
			for _, img := range m.Images {
				if img == "" {
					continue
				}
				p := openaiContentPart{Type: "image_url"}
				p.ImageURL = &struct {
					URL string `json:"url"`
				}{URL: "data:" + sniffImageMIME(img) + ";base64," + img}
				parts = append(parts, p)
			}
			if len(parts) > 0 {
				out.Content = parts
			}
		}
		if m.Role == "tool" {
			out.ToolCallID = m.ToolCallID
			out.Name = m.ToolName
		}
		for _, tc := range m.ToolCalls {
			fn := make(map[string]any, len(tc.Function))
			for k, v := range tc.Function {
				fn[k] = v
			}
			// [voron] OpenAI требует arguments как JSON-строку в истории сообщений
			if args, ok := fn["arguments"]; ok && args != nil {
				if b, err := json.Marshal(args); err == nil {
					fn["arguments"] = string(b)
				} else {
					fn["arguments"] = ""
				}
			}
			out.ToolCalls = append(out.ToolCalls, openaiOutCall{
				ID:       tc.ID,
				Type:     "function",
				Function: fn,
			})
		}
		openaiReq.Messages = append(openaiReq.Messages, out)
	}

	// [voron] universal external-model system prompt: applied here so raw API
	// clients get it too. Clients that already sent it (the TUIs read it from
	// ShowResponse.System) are detected by prependExternalSystemPrompt and the
	// prompt is not duplicated.
	openaiReq.Messages = prependExternalSystemPrompt(openaiReq.Messages, externalModelSystemPrompt(extRef.Provider.Name, extRef.ModelID))

	// Pass through options if present
	if req.Options != nil {
		if maxTokens, ok := req.Options["num_predict"].(float64); ok && maxTokens > 0 {
			tokens := int(maxTokens)
			openaiReq.MaxTokens = &tokens
		}
		if temp, ok := req.Options["temperature"].(float64); ok {
			openaiReq.Temperature = &temp
		}
		// [voron] tuning params: pass through to provider that supports them
		if topK, ok := req.Options["top_k"].(float64); ok && topK > 0 {
			k := int(topK)
			openaiReq.TopK = &k
		}
		if minP, ok := req.Options["min_p"].(float64); ok && minP > 0 {
			openaiReq.MinP = &minP
		}
		if rp, ok := req.Options["repeat_penalty"].(float64); ok && rp != 1.0 {
			openaiReq.RepetitionPenalty = &rp
		}
	}

	// [voron] reasoning: convert Ollama "think" field to provider format.
	// AITUNNEL style (default): {"reasoning": {"effort": "<level>"}}
	// OpenAI native style:      "reasoning_effort": "<level>"
	setReasoning := func(effort string) {
		if extRef != nil && strings.EqualFold(extRef.Provider.ReasoningStyle, "openai") {
			openaiReq.ReasoningEffort = &effort
		} else {
			// default: AITUNNEL format (nested object)
			openaiReq.Reasoning = map[string]any{"effort": effort}
		}
	}
	switch v := req.Think.(type) {
	case bool:
		if v {
			setReasoning("medium")
		} // false → no reasoning (provider default)
	case string:
		if v != "" && v != "none" && v != "off" {
			setReasoning(v)
		}
	}

	return json.Marshal(openaiReq)
}

func mapFinishReason(reason string) string {
	switch reason {
	case "stop":
		return "stop"
	case "length":
		return "length"
	case "tool_calls", "function_call":
		return "stop" // tools not supported in MVP
	default:
		return "stop"
	}
}

// reasoningTools400Marker — known казус прокси (gpt-6-luna): /v1/chat/completions
// с function tools отклоняется, когда reasoning включён по умолчанию.
const reasoningTools400Marker = "Function tools with reasoning_effort"

func postExternalChat(ctx context.Context, url string, apiKey string, body []byte) (*http.Response, error) {
	outReq, err := http.NewRequestWithContext(ctx, http.MethodPost, url, bytes.NewReader(body))
	if err != nil {
		return nil, err
	}
	outReq.Header.Set("Content-Type", "application/json")
	outReq.Header.Set("Authorization", "Bearer "+apiKey)
	return http.DefaultClient.Do(outReq)
}

func closeResponseBody(resp *http.Response) {
	if resp != nil && resp.Body != nil {
		resp.Body.Close()
	}
}

// containsReasoningTools400 читает тело 400-ответа и распознаёт known-казус.
// Если маркер не найден, прочитанные байты возвращаются в resp.Body,
// чтобы пасsthrough не потерял ответ upstream'а.
func containsReasoningTools400(resp *http.Response) bool {
	buf := make([]byte, 4096)
	n, _ := io.ReadFull(resp.Body, buf)
	if strings.Contains(string(buf[:n]), reasoningTools400Marker) {
		return true
	}
	resp.Body = io.NopCloser(io.MultiReader(bytes.NewReader(buf[:n]), resp.Body))
	return false
}

// withReasoningEffortNone подставляет "reasoning_effort":"none" в OpenAI-тело запроса.
func withReasoningEffortNone(body []byte) []byte {
	var m map[string]any
	if json.Unmarshal(body, &m) != nil {
		return nil
	}
	m["reasoning_effort"] = "none"
	out, err := marshalNoHTMLEscape(m)
	if err != nil {
		return nil
	}
	return out
}

// buildToolCallsOut converts accumulated OpenAI tool-call fragments into the
// Ollama api.ToolCall shape (arguments decoded to a map when possible).
func buildToolCallsOut(acc map[int]*openaiInCall) []ollamaOutCall {
	indices := make([]int, 0, len(acc))
	for i := range acc {
		indices = append(indices, i)
	}
	sort.Ints(indices)

	out := make([]ollamaOutCall, 0, len(indices))
	for _, i := range indices {
		frag := acc[i]
		argsAny := any(frag.Function.Arguments)
		if frag.Function.Arguments != "" && frag.Function.Arguments != "null" {
			var decoded any
			if err := json.Unmarshal([]byte(frag.Function.Arguments), &decoded); err == nil {
				argsAny = decoded
			}
		}
		out = append(out, ollamaOutCall{
			ID:       frag.ID,
			Function: map[string]any{"name": frag.Function.Name, "arguments": argsAny},
		})
	}
	return out
}
