package anthropic

import "testing"

func FuzzDecodeMessagesRequest(f *testing.F) {
	f.Add([]byte(`{"model":"claude","max_tokens":10,"messages":[{"role":"user","content":"hello"}]}`))
	f.Add([]byte(`{"model":"claude","messages":[]}`))
	f.Add([]byte(`null`))

	f.Fuzz(func(t *testing.T, data []byte) {
		_, _ = DecodeMessagesRequest(data)
	})
}
