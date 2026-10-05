package openai

import (
	"net/http"

	"github.com/phongsathornpt/kokekokkor/internal/protocol/internal/wireutil"
)

// requestModel resolves query-carried models first, as used by the
// Realtime WebSocket endpoint, then inspects the top-level JSON
// model field while reconstructing the exact bytes consumed by
// the decoder plus the unread remainder. The forwarder therefore
// receives the original wire body.
func requestModel(r *http.Request) string {
	return wireutil.PeekModel(r, "model")
}
