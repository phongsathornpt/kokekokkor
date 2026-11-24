package handler

import (
	"net/http"
)

// requestModel resolves query-carried models first, as used by the
// Realtime WebSocket endpoint, then inspects the top-level JSON
// model field while reconstructing the exact bytes consumed by
// the decoder plus the unread remainder. The forwarder therefore
// receives the original wire body.
func openaiRequestModel(r *http.Request) string {
	return PeekModel(r, "model")
}
