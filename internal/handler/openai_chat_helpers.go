package handler

import (
	"fmt"
	"strings"

	"github.com/phongsathornpt/kokekokkor/internal/domain/llm"
)

func flattenText(blocks []llm.ContentBlock) (string, error) {
	parts := make([]string, 0, len(blocks))
	for _, block := range blocks {
		text, ok := block.(llm.TextBlock)
		if !ok {
			return "", fmt.Errorf("chat tool results currently support text content only")
		}
		parts = append(parts, text.Text)
	}
	return strings.Join(parts, "\n"), nil
}
