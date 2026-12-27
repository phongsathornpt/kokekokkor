package handler

// mitm.kiro.handler.go — Kiro IDE CodeWhisperer JSON ↔ OpenAI SSE → AWS
// EventStream binary frame interceptor.

import (
	"bytes"
	"encoding/binary"
	"encoding/json"
	"fmt"
	"hash/crc32"
	"net/http"
	"sort"
	"strings"
)

// isBinaryEventStream detects AWS EventStream binary continuation frames so
// they can be passed through instead of parsed as JSON.
func isBinaryEventStream(buf []byte) bool {
	if len(buf) < 12 {
		return false
	}
	totalLen := binary.BigEndian.Uint32(buf[0:4])
	headersLen := binary.BigEndian.Uint32(buf[4:8])
	return totalLen > 12 && totalLen < 1_000_000 && headersLen < totalLen-12
}

func serveKiroIntercept(w http.ResponseWriter, r *http.Request, body []byte, mappedModel string, openAI http.Handler) {
	if openAI == nil {
		writeMITMError(w, http.StatusServiceUnavailable, "unavailable", "OpenAI handler is not configured")
		return
	}
	openAIBody, err := codeWhispererToOpenAI(body, mappedModel)
	if err != nil {
		writeMITMError(w, http.StatusBadRequest, "mitm_error", err.Error())
		return
	}

	outReq := r.Clone(r.Context())
	outReq.Method = http.MethodPost
	outReq.URL.Path = "/v1/chat/completions"
	outReq.URL.RawPath = ""
	outReq.URL.RawQuery = ""
	outReq.Body = newReadCloser(openAIBody)
	outReq.ContentLength = int64(len(openAIBody))
	outReq.Header.Set("Content-Type", "application/json")
	outReq.Header.Del("Authorization")
	outReq.Header.Del("Content-Length")

	ew := &kiroEventStreamWriter{
		dst:   w,
		state: &kiroStreamState{modelID: mappedModel, toolCalls: make(map[int]*kiroToolState)},
	}
	if f, ok := w.(http.Flusher); ok {
		ew.flusher = f
	}
	openAI.ServeHTTP(ew, outReq)
	ew.flush()
}

func codeWhispererToOpenAI(body []byte, mappedModel string) ([]byte, error) {
	var cw struct {
		ConversationState struct {
			History []struct {
				UserInputMessage         *cwUserInputMessage         `json:"userInputMessage"`
				AssistantResponseMessage *cwAssistantResponseMessage `json:"assistantResponseMessage"`
			} `json:"history"`
			CurrentMessage *struct {
				UserInputMessage *cwUserInputMessage `json:"userInputMessage"`
			} `json:"currentMessage"`
		} `json:"conversationState"`
	}
	if err := json.Unmarshal(body, &cw); err != nil {
		return nil, fmt.Errorf("decode codewhisperer request: %w", err)
	}

	var messages []map[string]any
	for _, item := range cw.ConversationState.History {
		if item.UserInputMessage != nil {
			messages = append(messages, convertCWUserMessage(item.UserInputMessage)...)
		} else if item.AssistantResponseMessage != nil {
			messages = append(messages, convertCWAssistantMessage(item.AssistantResponseMessage))
		}
	}
	if cw.ConversationState.CurrentMessage != nil && cw.ConversationState.CurrentMessage.UserInputMessage != nil {
		messages = append(messages, convertCWUserMessage(cw.ConversationState.CurrentMessage.UserInputMessage)...)
	}
	if len(messages) == 0 {
		return nil, fmt.Errorf("codewhisperer request produced 0 messages")
	}

	var cwTools []cwToolItem
	if cw.ConversationState.CurrentMessage != nil &&
		cw.ConversationState.CurrentMessage.UserInputMessage != nil &&
		cw.ConversationState.CurrentMessage.UserInputMessage.UserInputMessageContext != nil {
		cwTools = cw.ConversationState.CurrentMessage.UserInputMessage.UserInputMessageContext.Tools
	}
	if len(cwTools) == 0 {
		for _, h := range cw.ConversationState.History {
			if h.UserInputMessage != nil && h.UserInputMessage.UserInputMessageContext != nil && len(h.UserInputMessage.UserInputMessageContext.Tools) > 0 {
				cwTools = h.UserInputMessage.UserInputMessageContext.Tools
				break
			}
		}
	}

	req := map[string]any{
		"model":    mappedModel,
		"messages": messages,
		"stream":   true,
	}
	if len(cwTools) > 0 {
		tools := make([]map[string]any, 0, len(cwTools))
		for _, item := range cwTools {
			spec := item.ToolSpecification
			if spec == nil {
				spec = &cwToolSpec{Name: item.Name, Description: item.Description, InputSchema: item.InputSchema}
			}
			params := any(map[string]any{"type": "object", "properties": map[string]any{}, "required": []string{}})
			if spec.InputSchema != nil && len(spec.InputSchema.JSON) > 0 {
				params = spec.InputSchema.JSON
			}
			desc := spec.Description
			if desc == "" {
				desc = "Tool: " + spec.Name
			}
			tools = append(tools, map[string]any{
				"type": "function",
				"function": map[string]any{
					"name":        spec.Name,
					"description": desc,
					"parameters":  params,
				},
			})
		}
		req["tools"] = tools
		req["tool_choice"] = "auto"
	}
	return json.Marshal(req)
}

type cwUserInputMessage struct {
	Content                 string `json:"content"`
	ModelID                 string `json:"modelId"`
	UserInputMessageContext *struct {
		ToolResults []struct {
			ToolUseID string `json:"toolUseId"`
			Content   []struct {
				Text string `json:"text"`
			} `json:"content"`
		} `json:"toolResults"`
		Tools []cwToolItem `json:"tools"`
	} `json:"userInputMessageContext"`
	Images []struct {
		Format string `json:"format"`
		Source *struct {
			Bytes string `json:"bytes"`
		} `json:"source"`
	} `json:"images"`
}

type cwAssistantResponseMessage struct {
	Content  string `json:"content"`
	ToolUses []struct {
		ToolUseID string          `json:"toolUseId"`
		Name      string          `json:"name"`
		Input     json.RawMessage `json:"input"`
	} `json:"toolUses"`
}

type cwToolItem struct {
	ToolSpecification *cwToolSpec  `json:"toolSpecification"`
	Name              string       `json:"name"`
	Description       string       `json:"description"`
	InputSchema       *cwToolInput `json:"inputSchema"`
}

type cwToolSpec struct {
	Name        string       `json:"name"`
	Description string       `json:"description"`
	InputSchema *cwToolInput `json:"inputSchema"`
}

type cwToolInput struct {
	JSON json.RawMessage `json:"json"`
}

var inlineImageMIME = map[string]string{
	"png":  "image/png",
	"jpeg": "image/jpeg",
	"jpg":  "image/jpeg",
	"gif":  "image/gif",
	"webp": "image/webp",
}

func convertCWUserMessage(uim *cwUserInputMessage) []map[string]any {
	var out []map[string]any
	var toolResultsCount int
	if uim.UserInputMessageContext != nil {
		toolResultsCount = len(uim.UserInputMessageContext.ToolResults)
		for _, tr := range uim.UserInputMessageContext.ToolResults {
			parts := make([]string, 0, len(tr.Content))
			for _, c := range tr.Content {
				parts = append(parts, c.Text)
			}
			out = append(out, map[string]any{
				"role":         "tool",
				"tool_call_id": tr.ToolUseID,
				"content":      strings.Join(parts, "\n"),
			})
		}
	}

	var imageParts []map[string]any
	for _, img := range uim.Images {
		if img.Source == nil || img.Source.Bytes == "" {
			continue
		}
		mime, ok := inlineImageMIME[strings.ToLower(img.Format)]
		if !ok {
			continue
		}
		imageParts = append(imageParts, map[string]any{
			"type": "image_url",
			"image_url": map[string]any{
				"url": fmt.Sprintf("data:%s;base64,%s", mime, img.Source.Bytes),
			},
		})
	}

	text := strings.TrimSpace(uim.Content)
	if len(imageParts) > 0 {
		content := make([]map[string]any, 0, 1+len(imageParts))
		if text != "" {
			content = append(content, map[string]any{"type": "text", "text": text})
		}
		content = append(content, imageParts...)
		out = append(out, map[string]any{"role": "user", "content": content})
	} else if text != "" || toolResultsCount == 0 {
		out = append(out, map[string]any{"role": "user", "content": text})
	}
	return out
}

func convertCWAssistantMessage(arm *cwAssistantResponseMessage) map[string]any {
	if len(arm.ToolUses) == 0 {
		return map[string]any{"role": "assistant", "content": arm.Content}
	}
	toolCalls := make([]map[string]any, 0, len(arm.ToolUses))
	for i, tu := range arm.ToolUses {
		id := tu.ToolUseID
		if id == "" {
			id = fmt.Sprintf("call_%d", i)
		}
		args := "{}"
		if len(bytes.TrimSpace(tu.Input)) > 0 {
			var asStr string
			if err := json.Unmarshal(tu.Input, &asStr); err == nil {
				args = asStr
			} else {
				args = string(tu.Input)
			}
		}
		toolCalls = append(toolCalls, map[string]any{
			"id":   id,
			"type": "function",
			"function": map[string]any{
				"name":      tu.Name,
				"arguments": args,
			},
		})
	}
	msg := map[string]any{
		"role":       "assistant",
		"tool_calls": toolCalls,
	}
	if arm.Content != "" {
		msg["content"] = arm.Content
	} else {
		msg["content"] = nil
	}
	return msg
}

// buildEventStreamFrame encodes one AWS EventStream binary frame with Smithy
// system headers and IEEE CRC32 prelude + message checksums.
func buildEventStreamFrame(eventType string, payload any, contentType string) ([]byte, error) {
	if contentType == "" {
		contentType = "application/json"
	}
	var payloadBuf []byte
	switch v := payload.(type) {
	case string:
		payloadBuf = []byte(v)
	default:
		b, err := json.Marshal(v)
		if err != nil {
			return nil, err
		}
		payloadBuf = b
	}

	var headersBuf bytes.Buffer
	writeEventStreamHeader(&headersBuf, ":message-type", "event")
	writeEventStreamHeader(&headersBuf, ":event-type", eventType)
	writeEventStreamHeader(&headersBuf, ":content-type", contentType)

	headersLen := headersBuf.Len()
	totalLen := 4 + 4 + 4 + headersLen + len(payloadBuf) + 4
	frame := make([]byte, totalLen)
	binary.BigEndian.PutUint32(frame[0:4], uint32(totalLen))
	binary.BigEndian.PutUint32(frame[4:8], uint32(headersLen))
	binary.BigEndian.PutUint32(frame[8:12], crc32.ChecksumIEEE(frame[0:8]))
	copy(frame[12:12+headersLen], headersBuf.Bytes())
	copy(frame[12+headersLen:totalLen-4], payloadBuf)
	binary.BigEndian.PutUint32(frame[totalLen-4:], crc32.ChecksumIEEE(frame[:totalLen-4]))
	return frame, nil
}

func writeEventStreamHeader(buf *bytes.Buffer, name, value string) {
	buf.WriteByte(byte(len(name)))
	buf.WriteString(name)
	buf.WriteByte(7) // string type
	_ = binary.Write(buf, binary.BigEndian, uint16(len(value)))
	buf.WriteString(value)
}

type kiroToolState struct {
	id   string
	name string
}

type kiroStreamState struct {
	modelID      string
	toolCalls    map[int]*kiroToolState
	hasToolCalls bool
	finishSent   bool
	initialSent  bool
	inThink      bool
	thinkTag     string
	thinkClose   string
	thinkBuf     strings.Builder
	promptTokens int
	outputTokens int
	hasUsage     bool
}

type kiroEventStreamWriter struct {
	dst         http.ResponseWriter
	flusher     http.Flusher
	statusCode  int
	wroteHeader bool
	buf         bytes.Buffer
	state       *kiroStreamState
	writeErr    error
}

func (w *kiroEventStreamWriter) Header() http.Header { return w.dst.Header() }

func (w *kiroEventStreamWriter) WriteHeader(statusCode int) {
	if w.wroteHeader {
		return
	}
	w.wroteHeader = true
	w.statusCode = statusCode
	w.dst.Header().Del("Content-Length")
	if statusCode >= 200 && statusCode < 300 {
		w.dst.Header().Set("Content-Type", "application/vnd.amazon.eventstream")
		w.dst.Header().Set("Cache-Control", "no-cache")
		w.dst.Header().Set("Connection", "keep-alive")
	}
	w.dst.WriteHeader(statusCode)
}

func (w *kiroEventStreamWriter) Write(p []byte) (int, error) {
	if !w.wroteHeader {
		w.WriteHeader(http.StatusOK)
	}
	if w.writeErr != nil {
		return 0, w.writeErr
	}
	if w.statusCode >= 300 {
		return w.dst.Write(p)
	}
	if w.buf.Len()+len(p) > maxMITMSSELineBytes {
		w.writeErr = fmt.Errorf("MITM Kiro SSE line buffer exceeds %d byte limit", maxMITMSSELineBytes)
		return 0, w.writeErr
	}
	w.buf.Write(p)
	for {
		data := w.buf.Bytes()
		idx := bytes.IndexByte(data, '\n')
		if idx < 0 {
			break
		}
		if err := w.handleSSELine(data[:idx+1]); err != nil {
			w.writeErr = err
			return 0, err
		}
		w.buf.Next(idx + 1)
	}
	return len(p), nil
}

func (w *kiroEventStreamWriter) handleSSELine(line []byte) error {
	trimmed := bytes.TrimSpace(line)
	if !bytes.HasPrefix(trimmed, []byte("data:")) {
		return nil
	}
	data := bytes.TrimSpace(bytes.TrimPrefix(trimmed, []byte("data:")))
	if len(data) == 0 || bytes.Equal(data, []byte("[DONE]")) {
		return nil
	}
	var chunk openAISSEChunk
	if err := json.Unmarshal(data, &chunk); err != nil {
		return nil
	}
	for _, frame := range w.state.convertChunk(&chunk) {
		if _, err := w.dst.Write(frame); err != nil {
			return err
		}
	}
	if w.flusher != nil {
		w.flusher.Flush()
	}
	return nil
}

func (w *kiroEventStreamWriter) flush() {
	if w.statusCode >= 300 || w.writeErr != nil {
		return
	}
	if w.buf.Len() > 0 {
		rem := w.buf.Bytes()
		for len(rem) > 0 {
			idx := bytes.IndexByte(rem, '\n')
			var line []byte
			if idx < 0 {
				line = rem
				rem = nil
			} else {
				line = rem[:idx]
				rem = rem[idx+1:]
			}
			if err := w.handleSSELine(line); err != nil {
				w.writeErr = err
				w.buf.Reset()
				return
			}
		}
		w.buf.Reset()
	}
	for _, frame := range w.state.convertChunk(nil) {
		if _, err := w.dst.Write(frame); err != nil {
			w.writeErr = err
			return
		}
	}
	if w.flusher != nil {
		w.flusher.Flush()
	}
}

type openAISSEChunk struct {
	Model   string `json:"model"`
	Choices []struct {
		Delta struct {
			Content          string `json:"content"`
			ReasoningContent string `json:"reasoning_content"`
			ToolCalls        []struct {
				Index    int    `json:"index"`
				ID       string `json:"id"`
				Function *struct {
					Name      string `json:"name"`
					Arguments string `json:"arguments"`
				} `json:"function"`
			} `json:"tool_calls"`
		} `json:"delta"`
		FinishReason string `json:"finish_reason"`
	} `json:"choices"`
	Usage *struct {
		PromptTokens     int `json:"prompt_tokens"`
		CompletionTokens int `json:"completion_tokens"`
	} `json:"usage"`
}

func (s *kiroStreamState) withInitial(frames [][]byte) [][]byte {
	if s.initialSent {
		return frames
	}
	s.initialSent = true
	initFrame, err := buildEventStreamFrame("initial-response", map[string]string{"conversationId": ""}, "application/x-amz-json-1.0")
	if err != nil {
		return frames
	}
	return append([][]byte{initFrame}, frames...)
}

func (s *kiroStreamState) convertChunk(chunk *openAISSEChunk) [][]byte {
	if chunk == nil {
		if s.finishSent {
			return nil
		}
		var frames [][]byte
		if s.inThink && s.thinkBuf.Len() > 0 {
			s.inThink = false
			t := s.thinkBuf.String()
			s.thinkBuf.Reset()
			if f, err := buildEventStreamFrame("reasoningContentEvent", map[string]string{"content": t, "modelId": s.modelID}, ""); err == nil {
				frames = append(frames, f)
			}
		}
		if f, err := buildEventStreamFrame("messageStopEvent", map[string]any{}, ""); err == nil {
			frames = append(frames, f)
		}
		s.finishSent = true
		return s.withInitial(frames)
	}

	if s.modelID == "" && chunk.Model != "" {
		s.modelID = chunk.Model
	}
	modelID := s.modelID
	if modelID == "" {
		modelID = "unknown"
	}
	if chunk.Usage != nil {
		s.hasUsage = true
		s.promptTokens = chunk.Usage.PromptTokens
		s.outputTokens = chunk.Usage.CompletionTokens
	}
	if len(chunk.Choices) == 0 {
		return nil
	}

	choice := chunk.Choices[0]
	var frames [][]byte

	for _, tc := range choice.Delta.ToolCalls {
		s.hasToolCalls = true
		if tc.ID != "" && tc.Function != nil && tc.Function.Name != "" && s.toolCalls[tc.Index] == nil {
			s.toolCalls[tc.Index] = &kiroToolState{id: tc.ID, name: tc.Function.Name}
			if f, err := buildEventStreamFrame("toolUseEvent", map[string]any{"name": tc.Function.Name, "toolUseId": tc.ID}, ""); err == nil {
				frames = append(frames, f)
			}
		}
		if tc.Function != nil && tc.Function.Arguments != "" {
			st := s.toolCalls[tc.Index]
			name, id := tc.Function.Name, tc.ID
			if st != nil {
				if name == "" {
					name = st.name
				}
				if id == "" {
					id = st.id
				}
			}
			if f, err := buildEventStreamFrame("toolUseEvent", map[string]any{"input": tc.Function.Arguments, "name": name, "toolUseId": id}, ""); err == nil {
				frames = append(frames, f)
			}
		}
	}

	if choice.Delta.ReasoningContent != "" {
		if f, err := buildEventStreamFrame("reasoningContentEvent", map[string]string{"content": choice.Delta.ReasoningContent, "modelId": modelID}, ""); err == nil {
			frames = append(frames, f)
		}
	}
	if choice.Delta.Content != "" {
		thinking, text := s.extractThinking(choice.Delta.Content)
		if thinking != "" {
			if f, err := buildEventStreamFrame("reasoningContentEvent", map[string]string{"content": thinking, "modelId": modelID}, ""); err == nil {
				frames = append(frames, f)
			}
		}
		if text != "" {
			if f, err := buildEventStreamFrame("assistantResponseEvent", map[string]string{"content": text, "modelId": modelID}, ""); err == nil {
				frames = append(frames, f)
			}
		}
	}
	if choice.FinishReason != "" {
		frames = append(frames, s.emitFinish()...)
	}
	if len(frames) == 0 && !s.initialSent {
		return s.withInitial(nil)
	}
	return s.withInitial(frames)
}

func (s *kiroStreamState) emitFinish() [][]byte {
	var frames [][]byte
	if s.hasToolCalls {
		indices := make([]int, 0, len(s.toolCalls))
		for idx := range s.toolCalls {
			indices = append(indices, idx)
		}
		sort.Ints(indices)
		for _, idx := range indices {
			tc := s.toolCalls[idx]
			if f, err := buildEventStreamFrame("toolUseEvent", map[string]any{"name": tc.name, "stop": true, "toolUseId": tc.id}, ""); err == nil {
				frames = append(frames, f)
			}
		}
	} else {
		if f, err := buildEventStreamFrame("messageStopEvent", map[string]any{}, ""); err == nil {
			frames = append(frames, f)
		}
	}
	s.finishSent = true
	if s.hasUsage {
		if f, err := buildEventStreamFrame("usageEvent", map[string]int{"inputTokens": s.promptTokens, "outputTokens": s.outputTokens}, ""); err == nil {
			frames = append(frames, f)
		}
	}
	clear(s.toolCalls)
	return frames
}

const maxKiroThinkBufBytes = 256 << 10

func (s *kiroStreamState) extractThinking(text string) (thinking, plain string) {
	if s.inThink && s.thinkBuf.Len() > 0 {
		prevLen := s.thinkBuf.Len()
		s.thinkBuf.WriteString(text)
		working := s.thinkBuf.String()
		scanFrom := prevLen - (len(s.thinkClose) - 1)
		if scanFrom < len(s.thinkTag) {
			scanFrom = len(s.thinkTag)
		}
		endRel := strings.Index(strings.ToLower(working[scanFrom:]), s.thinkClose)
		if endRel < 0 {
			if len(working) > maxKiroThinkBufBytes {
				// Cap unclosed thinking buffering and flush raw text to avoid OOM.
				s.inThink = false
				s.thinkTag = ""
				s.thinkClose = ""
				s.thinkBuf.Reset()
				return "", working
			}
			return "", ""
		}
		endIdx := scanFrom + endRel
		thinking = working[len(s.thinkTag):endIdx]
		after := strings.TrimSpace(working[endIdx+len(s.thinkClose):])
		s.inThink = false
		s.thinkTag = ""
		s.thinkClose = ""
		s.thinkBuf.Reset()
		return thinking, after
	}

	if strings.IndexByte(text, '<') < 0 {
		return "", text
	}
	lower := strings.ToLower(text)
	var tag, closeTag string
	idxThink := strings.Index(lower, "<think>")
	idxThinking := strings.Index(lower, "<thinking>")
	startIdx := -1
	if idxThink >= 0 && (idxThinking < 0 || idxThink < idxThinking) {
		startIdx = idxThink
		tag = "<think>"
		closeTag = "</think>"
	} else if idxThinking >= 0 {
		startIdx = idxThinking
		tag = "<thinking>"
		closeTag = "</thinking>"
	}
	if startIdx < 0 {
		return "", text
	}
	endRel := strings.Index(lower[startIdx+len(tag):], closeTag)
	if endRel < 0 {
		tail := text[startIdx:]
		if len(tail) > maxKiroThinkBufBytes {
			// Cap unclosed thinking buffering and flush raw text to avoid OOM.
			return "", text
		}
		s.inThink = true
		s.thinkTag = tag
		s.thinkClose = closeTag
		s.thinkBuf.Reset()
		s.thinkBuf.WriteString(tail)
		return "", strings.TrimSpace(text[:startIdx])
	}
	endIdx := startIdx + len(tag) + endRel
	thinking = text[startIdx+len(tag) : endIdx]
	before := strings.TrimSpace(text[:startIdx])
	after := strings.TrimSpace(text[endIdx+len(closeTag):])
	return thinking, before + after
}
