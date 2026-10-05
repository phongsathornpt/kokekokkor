package anthropic

import (
	"net/http"

	"github.com/phongsathornpt/kokekokkor/internal/protocol/internal/wireutil"
)

func requestModel(r *http.Request) string {
	return wireutil.PeekModel(r, "")
}
