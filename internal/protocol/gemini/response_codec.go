package gemini

import (
	"encoding/json"
	"fmt"
	"unicode/utf8"

	"github.com/phongsathornpt/kokekokkor/internal/domain/llm"
	"github.com/phongsathornpt/kokekokkor/internal/protocol/internal/wireutil"
)

func DecodeGenerateContentResponse(data []byte) (llm.Response, error) {
	var wire generateContentResponse
	if err := json.Unmarshal(data, &wire); err != nil {
		return llm.Response{}, fmt.Errorf("decode Gemini generateContent response: %w", err)
	}
	var topObject map[string]json.RawMessage
	if err := json.Unmarshal(data, &topObject); err != nil {
		return llm.Response{}, err
	}
	metadata, err := wireutil.MetadataFromObject(topObject,
		[]string{"candidates", "usageMetadata", "modelVersion", "responseId"},
		map[string][]string{
			"usageMetadata": {"promptTokenCount", "candidatesTokenCount", "cachedContentTokenCount", "thoughtsTokenCount", "totalTokenCount"},
		})
	if err != nil {
		return llm.Response{}, err
	}
	if len(wire.Candidates) != 1 {
		return llm.Response{}, fmt.Errorf("Gemini response has %d candidates; cross-protocol translation requires exactly one", len(wire.Candidates))
	}
	candidate := wire.Candidates[0]
	var envelope struct {
		Candidates []json.RawMessage `json:"candidates"`
	}
	if err := json.Unmarshal(data, &envelope); err != nil {
		return llm.Response{}, fmt.Errorf("decode Gemini candidate metadata: %w", err)
	}
	var candidateMetadata map[string]json.RawMessage
	if len(envelope.Candidates) == 1 {
		candidateMetadata, err = wireutil.TopLevelMetadata(envelope.Candidates[0], "content", "finishReason")
		if err != nil {
			return llm.Response{}, err
		}
	}
	content, partMetadata, err := decodeGeminiParts(candidate.Content.Parts, 0, make(map[string]string))
	if err != nil {
		return llm.Response{}, fmt.Errorf("decode Gemini candidate: %w", err)
	}
	for key, value := range partMetadata {
		metadata = wireutil.PutMetadata(metadata, key, value)
	}
	if raw := candidateMetadata["groundingMetadata"]; len(raw) != 0 {
		grounded, consumed, err := applyGeminiGrounding(content, raw)
		if err != nil {
			return llm.Response{}, err
		}
		content = grounded
		if consumed {
			delete(candidateMetadata, "groundingMetadata")
		}
	}
	if len(candidateMetadata) != 0 {
		raw, err := json.Marshal(candidateMetadata)
		if err != nil {
			return llm.Response{}, err
		}
		metadata = wireutil.PutMetadata(metadata, "gemini.candidate", raw)
	}
	response := llm.Response{
		ID:         wire.ResponseID,
		Model:      wire.ModelVersion,
		Content:    content,
		StopReason: decodeGeminiFinishReason(candidate.FinishReason, content),
		Metadata:   metadata,
	}
	if wire.UsageMetadata != nil {
		response.Usage = usageFromMetadata(wire.UsageMetadata)
	}
	return response, nil
}

func EncodeGenerateContentResponse(response llm.Response) ([]byte, error) {
	parts, err := encodeGeminiParts(response.Content, make(map[string]string))
	if err != nil {
		return nil, fmt.Errorf("encode Gemini response content: %w", err)
	}
	finishReason, err := encodeGeminiFinishReason(response.StopReason)
	if err != nil {
		return nil, err
	}
	wire := generateContentResponse{
		Candidates: []geminiCandidate{{
			Content:      geminiContent{Role: "model", Parts: parts},
			FinishReason: finishReason,
		}},
		UsageMetadata: usageMetadata(response.Usage),
		ModelVersion:  response.Model,
		ResponseID:    response.ID,
	}
	data, err := json.Marshal(wire)
	if err != nil {
		return nil, fmt.Errorf("encode Gemini generateContent response: %w", err)
	}
	return data, nil
}

var geminiFinishReasons = map[string]llm.StopReason{
	"":                   llm.StopReasonEndTurn,
	"STOP":               llm.StopReasonEndTurn,
	"MAX_TOKENS":         llm.StopReasonMaxTokens,
	"SAFETY":             llm.StopReasonContentBlock,
	"RECITATION":         llm.StopReasonContentBlock,
	"BLOCKLIST":          llm.StopReasonContentBlock,
	"PROHIBITED_CONTENT": llm.StopReasonContentBlock,
	"SPII":               llm.StopReasonContentBlock,
}

var geminiFinishReasonValues = map[llm.StopReason]string{
	llm.StopReasonEndTurn:      "STOP",
	llm.StopReasonStopSequence: "STOP",
	llm.StopReasonToolUse:      "STOP",
	llm.StopReasonMaxTokens:    "MAX_TOKENS",
	llm.StopReasonContentBlock: "SAFETY",
}

func decodeGeminiFinishReason(reason string, content []llm.ContentBlock) llm.StopReason {
	for _, block := range content {
		if _, ok := block.(llm.ToolCallBlock); ok {
			return llm.StopReasonToolUse
		}
	}
	return wireutil.DecodeStopReason(reason, geminiFinishReasons)
}

func encodeGeminiFinishReason(reason llm.StopReason) (string, error) {
	return wireutil.EncodeStopReason(reason, "for Gemini", geminiFinishReasonValues)
}

func usageFromMetadata(metadata *geminiUsageMetadata) llm.Usage {
	return llm.Usage{
		InputTokens:     metadata.PromptTokenCount,
		OutputTokens:    metadata.CandidatesTokenCount,
		CacheReadTokens: metadata.CachedContentTokenCount,
		ReasoningTokens: metadata.ThoughtsTokenCount,
	}
}

func usageMetadata(usage llm.Usage) *geminiUsageMetadata {
	return &geminiUsageMetadata{
		PromptTokenCount:        usage.InputTokens,
		CandidatesTokenCount:    usage.OutputTokens,
		CachedContentTokenCount: usage.CacheReadTokens,
		ThoughtsTokenCount:      usage.ReasoningTokens,
		TotalTokenCount:         usage.InputTokens + usage.OutputTokens,
	}
}

func applyGeminiGrounding(content []llm.ContentBlock, raw json.RawMessage) ([]llm.ContentBlock, bool, error) {
	var object map[string]json.RawMessage
	if err := json.Unmarshal(raw, &object); err != nil {
		return nil, false, fmt.Errorf("decode Gemini groundingMetadata: %w", err)
	}
	for key := range object {
		if key != "groundingChunks" && key != "groundingSupports" && key != "webSearchQueries" {
			return content, false, nil
		}
	}

	var grounding struct {
		WebSearchQueries []string `json:"webSearchQueries"`
		Chunks           []struct {
			Web *struct {
				URI   string `json:"uri"`
				Title string `json:"title"`
			} `json:"web,omitempty"`
		} `json:"groundingChunks"`
		Supports []struct {
			GroundingChunkIndices []int `json:"groundingChunkIndices"`
			Segment               struct {
				PartIndex  int `json:"partIndex"`
				StartIndex int `json:"startIndex"`
				EndIndex   int `json:"endIndex"`
			} `json:"segment"`
		} `json:"groundingSupports"`
	}
	if err := json.Unmarshal(raw, &grounding); err != nil {
		return nil, false, fmt.Errorf("decode Gemini grounding metadata: %w", err)
	}

	out := append([]llm.ContentBlock(nil), content...)
	runeTables := make(map[int][]int, len(out))
	for _, support := range grounding.Supports {
		if support.Segment.PartIndex < 0 || support.Segment.PartIndex >= len(out) {
			return nil, false, fmt.Errorf("Gemini grounding segment partIndex %d is out of range", support.Segment.PartIndex)
		}
		text, ok := out[support.Segment.PartIndex].(llm.TextBlock)
		if !ok {
			return nil, false, fmt.Errorf("Gemini grounding segment references non-text part %d", support.Segment.PartIndex)
		}
		table, ok := runeTables[support.Segment.PartIndex]
		if !ok {
			table = buildRunePrefixTable(text.Text)
			runeTables[support.Segment.PartIndex] = table
		}
		start, err := runeIndexFromPrefixTable(text.Text, table, support.Segment.StartIndex)
		if err != nil {
			return nil, false, err
		}
		end, err := runeIndexFromPrefixTable(text.Text, table, support.Segment.EndIndex)
		if err != nil {
			return nil, false, err
		}
		for _, index := range support.GroundingChunkIndices {
			if index < 0 || index >= len(grounding.Chunks) || grounding.Chunks[index].Web == nil || grounding.Chunks[index].Web.URI == "" {
				return content, false, nil
			}
			web := grounding.Chunks[index].Web
			text.Citations = append(text.Citations, llm.URLCitation{
				StartIndex: start,
				EndIndex:   end,
				URL:        web.URI,
				Title:      web.Title,
			})
		}
		out[support.Segment.PartIndex] = text
	}
	if len(grounding.WebSearchQueries) != 0 {
		out = append([]llm.ContentBlock{llm.WebSearchCallBlock{
			Queries: append([]string(nil), grounding.WebSearchQueries...),
		}}, out...)
	}
	return out, true, nil
}

func runeIndexForByteOffset(text string, offset int) (int, error) {
	return runeIndexFromPrefixTable(text, buildRunePrefixTable(text), offset)
}

// buildRunePrefixTable returns prefix[i], the rune count of text[:i], for
// every byte index i. One table per text part makes repeated grounding offset
// lookups O(1) instead of re-scanning the prefix on every segment.
func buildRunePrefixTable(text string) []int {
	prefix := make([]int, len(text)+1)
	count := 0
	for i := 0; i < len(text); {
		prefix[i] = count
		_, width := utf8.DecodeRuneInString(text[i:])
		if width < 1 {
			width = 1
		}
		count++
		for j := 1; j < width && i+j <= len(text); j++ {
			prefix[i+j] = count - 1
		}
		i += width
	}
	prefix[len(text)] = count
	return prefix
}

func runeIndexFromPrefixTable(text string, prefix []int, offset int) (int, error) {
	if offset < 0 || offset > len(text) {
		return 0, fmt.Errorf("Gemini grounding byte offset %d is out of range", offset)
	}
	if len(prefix) != len(text)+1 {
		return runeIndexForByteOffsetSlow(text, offset)
	}
	if offset != len(text) && offset > 0 && (text[offset]&0xc0) == 0x80 {
		return 0, fmt.Errorf("Gemini grounding byte offset %d splits a UTF-8 code point", offset)
	}
	return prefix[offset], nil
}

func runeIndexForByteOffsetSlow(text string, offset int) (int, error) {
	if offset < 0 || offset > len(text) {
		return 0, fmt.Errorf("Gemini grounding byte offset %d is out of range", offset)
	}
	if offset != len(text) && offset > 0 && (text[offset]&0xc0) == 0x80 {
		return 0, fmt.Errorf("Gemini grounding byte offset %d splits a UTF-8 code point", offset)
	}
	return len([]rune(text[:offset])), nil
}
