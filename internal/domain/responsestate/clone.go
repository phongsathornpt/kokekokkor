package responsestate

import "github.com/phongsathornpt/kokekokkor/internal/domain/llm"

// CloneMessages returns a copy of messages whose Content slices are also
// copied, so a caller can append to or mutate the result without reaching back
// into the original. Message values are otherwise copied as-is: block values
// are immutable by convention once decoded.
func CloneMessages(messages []llm.Message) []llm.Message {
	result := make([]llm.Message, len(messages))
	for i, message := range messages {
		result[i] = message
		result[i].Content = append([]llm.ContentBlock(nil), message.Content...)
	}
	return result
}

// CloneMetadata copies metadata, returning nil for an empty map so a
// round-tripped record stays comparable to one that never had metadata.
func CloneMetadata(metadata map[string]string) map[string]string {
	if len(metadata) == 0 {
		return nil
	}
	result := make(map[string]string, len(metadata))
	for key, value := range metadata {
		result[key] = value
	}
	return result
}
