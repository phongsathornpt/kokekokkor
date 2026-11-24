// Package fiberhttp is the gated Fiber v3 edge adapter. The stdlib mux in
// internal/handler remains the default engine; Fiber only fronts it via the
// official adaptor until the Hijacker/Flusher path (pure-Go websocket + SSE
// streams) is proven behind KOKEKOKKOR_HTTP_ENGINE=fiber.
package handler

import (
	"net/http"

	"github.com/gofiber/fiber/v3"
	"github.com/gofiber/fiber/v3/middleware/adaptor"
)

type Engine struct {
	app     *fiber.App
	handler http.Handler
}

func NewEngine(handler http.Handler) *Engine {
	app := fiber.New()
	app.Use(adaptor.HTTPHandler(handler))
	return &Engine{app: app, handler: handler}
}

func (e *Engine) App() *fiber.App { return e.app }

func (e *Engine) Handler() http.Handler { return e.handler }
