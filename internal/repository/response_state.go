package repository

import (
	"context"

	"github.com/phongsathornpt/kokekokkor/internal/domain/entity"
)

// ResponseState persists Responses API state and conversations.
type ResponseState interface {
	LoadResponse(context.Context, string) (entity.ResponseRecord, error)
	SaveResponse(context.Context, string, entity.ResponseRecord) error
	DeleteResponse(context.Context, string) error
	LoadConversation(context.Context, string) (entity.Conversation, error)
	SaveConversation(context.Context, entity.Conversation) error
	DeleteConversation(context.Context, string) error
}
