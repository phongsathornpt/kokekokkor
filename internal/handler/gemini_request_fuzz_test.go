package handler

import "testing"

func FuzzDecodeGenerateContentRequest(f *testing.F) {
	f.Add([]byte(`{"contents":[{"role":"user","parts":[{"text":"hello"}]}]}`))
	f.Add([]byte(`{"systemInstruction":{"parts":[{"text":"sys"}]},"contents":[]}`))
	f.Add([]byte(`null`))

	f.Fuzz(func(t *testing.T, data []byte) {
		_, _ = DecodeGenerateContentRequest(data)
	})
}
