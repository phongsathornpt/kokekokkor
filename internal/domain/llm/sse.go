package llm

// Event is one decoded SSE event (shared wire envelope).
type Event struct {
	Name string
	Data []byte
}
