package handler

import (
	"bytes"
	"github.com/phongsathornpt/kokekokkor/internal/domain/llm"
	"testing"
)

func FuzzDecode(f *testing.F) {
	f.Add([]byte("event: delta\ndata: hello\n\n"))
	f.Add([]byte("data: first\ndata: second\n\n"))
	f.Add([]byte(": keepalive\n\n"))

	f.Fuzz(func(t *testing.T, input []byte) {
		err := Decode(bytes.NewReader(input), func(event llm.Event) error {
			if len(event.Data) > maxEventDataBytes {
				t.Fatalf("decoded event data = %d bytes, limit = %d", len(event.Data), maxEventDataBytes)
			}
			return nil
		})
		_ = err
	})
}
