package handler

import (
	"encoding/json"
	"fmt"
	"strings"
	"time"

	"github.com/phongsathornpt/kokekokkor/internal/domain/llm"
)

func EncodeResponsesResponse(response llm.Response) ([]byte, error) {
	status := "completed"
	var incomplete any
	switch response.StopReason {
	case llm.StopReasonEndTurn, llm.StopReasonStopSequence, llm.StopReasonToolUse, llm.StopReasonContentBlock:
	case llm.StopReasonMaxTokens:
		status = "incomplete"
		incomplete = map[string]string{"reason": "max_output_tokens"}
	default:
		return nil, fmt.Errorf("unsupported canonical stop reason %q for Responses", response.StopReason)
	}

	output, outputText, err := encodeResponsesOutput(response)
	if err != nil {
		return nil, err
	}
	now := time.Now().Unix()
	if response.CreatedAt != 0 {
		now = response.CreatedAt
	}
	response.ID = NormalizeResponsesID(response.ID)
	var conversation *responseConversation
	if response.ConversationID != "" {
		conversation = &responseConversation{ID: response.ConversationID}
	}
	wire := responseObject{
		ID:                 response.ID,
		Object:             "response",
		CreatedAt:          now,
		Status:             status,
		Error:              nil,
		IncompleteDetails:  incomplete,
		Model:              response.Model,
		PreviousResponseID: response.PreviousResponseID,
		Conversation:       conversation,
		Background:         response.Background,
		Store:              response.Store,
		Output:             output,
		OutputText:         outputText,
		Usage:              encodeResponsesUsage(response.Usage),
	}
	if status == "completed" {
		wire.CompletedAt = now
	}

	encoded, err := json.Marshal(wire)
	if err != nil {
		return nil, fmt.Errorf("encode OpenAI Responses response: %w", err)
	}
	return encoded, nil
}

func encodeResponsesUsage(usage llm.Usage) responseUsage {
	return responseUsage{
		InputTokens: usage.InputTokens,
		InputTokensDetails: responseInputTokenDetails{
			CachedTokens:     usage.CacheReadTokens,
			CacheWriteTokens: usage.CacheWriteTokens,
		},
		OutputTokens: usage.OutputTokens,
		OutputTokensDetail: responseOutputTokenDetails{
			ReasoningTokens: usage.ReasoningTokens,
		},
		TotalTokens: usage.InputTokens + usage.OutputTokens,
	}
}

func encodeResponsesOutput(response llm.Response) ([]responseOutputItem, string, error) {
	items := make([]responseOutputItem, 0, len(response.Content))
	var allText []string
	var textParts []responseOutputPart
	messageIndex := 0
	callIndex := 0
	searchIndex := 0
	reasoningIndex := 0
	isRefusal := response.StopReason == llm.StopReasonContentBlock

	flushText := func() {
		if len(textParts) == 0 {
			return
		}
		items = append(items, responseOutputItem{
			ID:      fmt.Sprintf("msg_gateway_%d", messageIndex),
			Type:    "message",
			Status:  "completed",
			Role:    "assistant",
			Content: append([]responseOutputPart(nil), textParts...),
		})
		messageIndex++
		textParts = textParts[:0]
	}

	for _, block := range response.Content {
		switch value := block.(type) {
		case llm.TextBlock:
			if isRefusal {
				textParts = append(textParts, responseOutputPart{
					Type:    "refusal",
					Refusal: value.Text,
				})
				continue
			}
			annotations := make([]any, 0, len(value.Citations))
			for _, citation := range value.Citations {
				annotations = append(annotations, responseURLCitation{
					Type:       "url_citation",
					StartIndex: citation.StartIndex,
					EndIndex:   citation.EndIndex,
					URL:        citation.URL,
					Title:      citation.Title,
				})
			}
			textParts = append(textParts, responseOutputPart{
				Type:        "output_text",
				Text:        value.Text,
				Annotations: annotations,
			})
			allText = append(allText, value.Text)

		case llm.WebSearchCallBlock:
			flushText()
			items = append(items, responseOutputItem{
				ID:     fmt.Sprintf("ws_gateway_%d", searchIndex),
				Type:   "web_search_call",
				Status: "completed",
				Action: &responseWebSearchAction{
					Type:    "search",
					Queries: append([]string(nil), value.Queries...),
				},
			})
			searchIndex++

		case llm.ToolCallBlock:
			flushText()
			items = append(items, responseOutputItem{
				ID:        fmt.Sprintf("fc_gateway_%d", callIndex),
				Type:      "function_call",
				Status:    "completed",
				CallID:    value.ID,
				Name:      value.Name,
				Arguments: string(value.Arguments),
			})
			callIndex++

		case llm.ReasoningBlock:
			flushText()
			if value.Text == "" {
				continue
			}
			items = append(items, responseOutputItem{
				ID:     fmt.Sprintf("rs_gateway_%d", reasoningIndex),
				Type:   "reasoning",
				Status: "completed",
				Summary: []responseSummaryPart{{
					Type: "summary_text",
					Text: value.Text,
				}},
			})
			reasoningIndex++

		default:
			return nil, "", fmt.Errorf("canonical response block %T cannot be represented in Responses output", block)
		}
	}
	flushText()
	return items, strings.Join(allText, ""), nil
}
