package handler

import (
	"net/http"
)

func anthropicRequestModel(r *http.Request) string {
	return PeekModel(r, "")
}
