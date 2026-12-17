package handler

import (
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"mime"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

// referencePeekModel is the previous encoding/json-decoder implementation.
// Differential tests keep the byte scanner behaviorally compatible.
func referencePeekModel(r *http.Request, queryParam string) string {
	if r == nil {
		return ""
	}
	if queryParam != "" {
		if model := strings.TrimSpace(r.URL.Query().Get(queryParam)); model != "" {
			return model
		}
	}
	if r.Body == nil {
		return ""
	}
	contentType := r.Header.Get("Content-Type")
	if contentType != "" {
		mediaType, _, err := mime.ParseMediaType(contentType)
		if err != nil || (mediaType != "application/json" && !strings.HasSuffix(mediaType, "+json")) {
			return ""
		}
	}
	original := r.Body
	var captured bytes.Buffer
	decoder := json.NewDecoder(io.TeeReader(original, &captured))
	model, _ := referenceTopLevelModel(decoder)
	r.Body = &testReplayBody{
		Reader: io.MultiReader(bytes.NewReader(captured.Bytes()), original),
		Closer: original,
	}
	return model
}

func referenceTopLevelModel(decoder *json.Decoder) (string, error) {
	token, err := decoder.Token()
	if err != nil {
		return "", err
	}
	opening, ok := token.(json.Delim)
	if !ok || opening != '{' {
		return "", nil
	}
	for decoder.More() {
		keyToken, err := decoder.Token()
		if err != nil {
			return "", err
		}
		key, ok := keyToken.(string)
		if !ok {
			return "", nil
		}
		if key == "model" {
			var model string
			if err := decoder.Decode(&model); err != nil {
				return "", err
			}
			return model, nil
		}
		if err := referenceSkipJSONValue(decoder); err != nil {
			return "", err
		}
	}
	return "", nil
}

func referenceSkipJSONValue(decoder *json.Decoder) error {
	return referenceSkipJSONValueDepth(decoder, 0)
}

func referenceSkipJSONValueDepth(decoder *json.Decoder, depth int) error {
	if depth > maxPeekJSONDepth {
		return errors.New("too deep")
	}
	token, err := decoder.Token()
	if err != nil {
		return err
	}
	delim, ok := token.(json.Delim)
	if !ok {
		return nil
	}
	switch delim {
	case '{':
		for decoder.More() {
			if _, err := decoder.Token(); err != nil {
				return err
			}
			if err := referenceSkipJSONValueDepth(decoder, depth+1); err != nil {
				return err
			}
		}
		_, err = decoder.Token()
		return err
	case '[':
		for decoder.More() {
			if err := referenceSkipJSONValueDepth(decoder, depth+1); err != nil {
				return err
			}
		}
		_, err = decoder.Token()
		return err
	default:
		return nil
	}
}

type testReplayBody struct {
	io.Reader
	io.Closer
}

type chunkedReadCloser struct {
	data  []byte
	at    int
	chunk int
}

func (r *chunkedReadCloser) Read(p []byte) (int, error) {
	if r.at >= len(r.data) {
		return 0, io.EOF
	}
	size := len(p)
	if r.chunk > 0 && size > r.chunk {
		size = r.chunk
	}
	if remaining := len(r.data) - r.at; size > remaining {
		size = remaining
	}
	n := copy(p[:size], r.data[r.at:])
	r.at += n
	return n, nil
}

func (r *chunkedReadCloser) Close() error { return nil }

func TestPeekModelMatchesReferenceAndReplaysBody(t *testing.T) {
	cases := []struct {
		name        string
		body        string
		query       string
		contentType string
		want        string
	}{
		{name: "model first", body: `{"model":"gpt-4o","messages":[]}`, contentType: "application/json", want: "gpt-4o"},
		{name: "model last", body: `{"messages":[{"role":"user","content":"hi"}],"model":"claude"}`, contentType: "application/json", want: "claude"},
		{name: "fake model in content", body: `{"messages":[{"role":"user","content":"\"model\":\"fake\""}],"model":"real"}`, contentType: "application/json", want: "real"},
		{name: "nested model ignored", body: `{"messages":[{"model":"nested"}],"model":"top"}`, contentType: "application/json", want: "top"},
		{name: "escaped model value", body: `{"model":"m\u006fd\u0065l-1"}`, contentType: "application/json", want: "model-1"},
		{name: "escaped key", body: `{"mod\u0065l":"gpt"}`, contentType: "application/json", want: "gpt"},
		{name: "whitespace", body: " \n\t{ \"model\" : \" spaced \" }", contentType: "application/json", want: " spaced "},
		{name: "empty model", body: `{"model":""}`, contentType: "application/json", want: ""},
		{name: "non-string model", body: `{"model":123}`, contentType: "application/json", want: ""},
		{name: "null model", body: `{"model":null}`, contentType: "application/json", want: ""},
		{name: "object model", body: `{"model":{}}`, contentType: "application/json", want: ""},
		{name: "array root", body: `[{"model":"x"}]`, contentType: "application/json", want: ""},
		{name: "malformed", body: `{"messages":[`, contentType: "application/json", want: ""},
		{name: "invalid escape before model", body: `{"x":"\q","model":"m"}`, contentType: "application/json", want: ""},
		{name: "control char before model", body: "{\"x\":\"a\nb\",\"model\":\"m\"}", contentType: "application/json", want: ""},
		{name: "missing colon before model", body: `{"x" "v","model":"m"}`, contentType: "application/json", want: ""},
		{name: "missing comma before model", body: `{"x":"v" "y":"w","model":"m"}`, contentType: "application/json", want: ""},
		{name: "invalid nested array before model", body: `{"x":[1 2],"model":"m"}`, contentType: "application/json", want: ""},
		{name: "invalid nested object before model", body: `{"x":{"a" 1},"model":"m"}`, contentType: "application/json", want: ""},
		{name: "invalid utf8 model", body: "{\"model\":\"bad\xff\"}", contentType: "application/json", want: "bad\ufffd"},
		{name: "truncated after model", body: `{"model":"gpt"`, contentType: "application/json", want: "gpt"},
		{name: "primitives before model", body: `{"a":true,"b":false,"c":null,"d":-1.25e+3,"model":"m"}`, contentType: "application/json", want: "m"},
		{name: "invalid number before model", body: `{"n":01,"model":"m"}`, contentType: "application/json", want: ""},
		{name: "deep nesting before model", body: `{"n":` + strings.Repeat("[", 70) + strings.Repeat("]", 70) + `,"model":"m"}`, contentType: "application/json", want: ""},
		{name: "suffix json media type", body: `{"model":"m"}`, contentType: "application/problem+json", want: "m"},
		{name: "json with charset", body: `{"model":"m"}`, contentType: "application/json; charset=utf-8", want: "m"},
		{name: "non-json media type", body: `{"model":"m"}`, contentType: "text/plain", want: ""},
		{name: "query model", body: `{"model":"body"}`, query: "?model=query", contentType: "application/json", want: "query"},
	}
	for _, tc := range cases {
		for _, chunk := range []int{0, 1, 7, 64} {
			t.Run(tc.name, func(t *testing.T) {
				newRequest := func() *http.Request {
					url := "/v1/chat/completions" + tc.query
					req := httptest.NewRequest(http.MethodPost, url, nil)
					req.Header.Set("Content-Type", tc.contentType)
					req.Body = &chunkedReadCloser{data: []byte(tc.body), chunk: chunk}
					req.ContentLength = int64(len(tc.body))
					return req
				}
				gotReq := newRequest()
				got := PeekModel(gotReq, "model")
				if got != tc.want {
					t.Fatalf("PeekModel(chunk=%d) = %q, want %q", chunk, got, tc.want)
				}
				replayed, err := io.ReadAll(gotReq.Body)
				if err != nil {
					t.Fatalf("read replayed body: %v", err)
				}
				if string(replayed) != tc.body {
					t.Fatalf("replayed body = %q, want %q", string(replayed), tc.body)
				}

				refReq := newRequest()
				want := referencePeekModel(refReq, "model")
				if want != got {
					t.Fatalf("reference = %q, fast = %q", want, got)
				}
			})
		}
	}
}

func FuzzPeekModelMatchesReference(f *testing.F) {
	for _, seed := range []string{
		`{"model":"gpt-4o","messages":[]}`,
		`{"messages":[{"role":"user","content":"hi"}],"model":"claude"}`,
		`{"a":true,"b":false,"c":null,"d":-1.25e+3,"model":"m"}`,
		`{"mod\u0065l":"m"}`,
		`{"x":"\q","model":"m"}`,
		`{"x":[1 2],"model":"m"}`,
		`{"x":"\u0041\ud83d\ude00","model":"m"}`,
	} {
		f.Add([]byte(seed))
	}
	f.Fuzz(func(t *testing.T, body []byte) {
		if len(body) > 1<<16 {
			t.Skip()
		}
		for _, chunk := range []int{0, 1, 7} {
			newRequest := func() *http.Request {
				req := httptest.NewRequest(http.MethodPost, "/v1/chat/completions", nil)
				req.Header.Set("Content-Type", "application/json")
				req.Body = &chunkedReadCloser{data: body, chunk: chunk}
				req.ContentLength = int64(len(body))
				return req
			}
			gotReq := newRequest()
			got := PeekModel(gotReq, "model")
			want := referencePeekModel(newRequest(), "model")
			if got != want {
				t.Fatalf("chunk=%d body=%q: fast=%q reference=%q", chunk, body, got, want)
			}
			replayed, err := io.ReadAll(gotReq.Body)
			if err != nil {
				t.Fatalf("chunk=%d read replayed body: %v", chunk, err)
			}
			if !bytes.Equal(replayed, body) {
				t.Fatalf("chunk=%d replayed=%q want=%q", chunk, replayed, body)
			}
		}
	})
}
