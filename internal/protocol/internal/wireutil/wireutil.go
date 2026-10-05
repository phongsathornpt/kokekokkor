// Package wireutil consolidates the JSON wire-format helpers shared
// by the OpenAI, Anthropic, and Gemini protocol codecs: request
// model peeking, metadata passthrough, and value-table mappings
// between wire strings and the canonical LLM domain. Keeping these
// in one place prevents the per-protocol codecs from drifting apart
// on identical mechanics.
package wireutil

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"mime"
	"net/http"
	"strings"

	"github.com/phongsathornpt/kokekokkor/internal/domain/llm"
)

// PeekModel resolves a model carried in the request query string when
// queryParam is non-empty, then peeks at the top-level JSON "model"
// field while restoring the original body bytes so the request can be
// replayed verbatim downstream.
func PeekModel(r *http.Request, queryParam string) string {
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
	model, _ := topLevelModel(decoder)

	r.Body = &replayReadCloser{
		Reader: io.MultiReader(bytes.NewReader(captured.Bytes()), original),
		Closer: original,
	}
	return model
}

func topLevelModel(decoder *json.Decoder) (string, error) {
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
		if err := skipJSONValue(decoder); err != nil {
			return "", err
		}
	}
	return "", nil
}

func skipJSONValue(decoder *json.Decoder) error {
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
			if err := skipJSONValue(decoder); err != nil {
				return err
			}
		}
		_, err = decoder.Token()
		return err
	case '[':
		for decoder.More() {
			if err := skipJSONValue(decoder); err != nil {
				return err
			}
		}
		_, err = decoder.Token()
		return err
	default:
		return nil
	}
}

type replayReadCloser struct {
	io.Reader
	io.Closer
}

// StreamFlag decodes the top-level "stream" boolean from a request body.
func StreamFlag(data []byte) (bool, error) {
	var request struct {
		Stream bool `json:"stream"`
	}
	if err := json.Unmarshal(data, &request); err != nil {
		return false, err
	}
	return request.Stream, nil
}

// RawNonNull reports whether raw carries a JSON value other than null.
func RawNonNull(raw json.RawMessage) bool {
	return len(raw) != 0 && string(raw) != "null"
}

// CloneRaw returns an independent copy of raw.
func CloneRaw(raw json.RawMessage) json.RawMessage {
	if raw == nil {
		return nil
	}
	return append(json.RawMessage(nil), raw...)
}

// MergeMetadata merges metadata into known without overwriting keys that
// known already carries.
func MergeMetadata(known []byte, metadata map[string]json.RawMessage) ([]byte, error) {
	if len(metadata) == 0 {
		return known, nil
	}
	var object map[string]json.RawMessage
	if err := json.Unmarshal(known, &object); err != nil {
		return nil, err
	}
	for key, value := range metadata {
		if _, exists := object[key]; exists {
			continue
		}
		object[key] = CloneRaw(value)
	}
	return json.Marshal(object)
}

// TopLevelMetadata returns the keys of the JSON object in data that are
// not listed as known. It returns a nil map when no unknown keys remain.
func TopLevelMetadata(data []byte, known ...string) (map[string]json.RawMessage, error) {
	var object map[string]json.RawMessage
	if err := json.Unmarshal(data, &object); err != nil {
		return nil, err
	}
	for _, key := range known {
		delete(object, key)
	}
	if len(object) == 0 {
		return nil, nil
	}
	return object, nil
}

// NestedExtras returns the keys of data[field] that are not listed as
// known, or nil when the field is absent or not a JSON object.
func NestedExtras(data []byte, field string, known ...string) json.RawMessage {
	var object map[string]json.RawMessage
	if json.Unmarshal(data, &object) != nil {
		return nil
	}
	raw, ok := object[field]
	if !ok {
		return nil
	}
	var nested map[string]json.RawMessage
	if json.Unmarshal(raw, &nested) != nil {
		return raw
	}
	for _, key := range known {
		delete(nested, key)
	}
	if len(nested) == 0 {
		return nil
	}
	encoded, _ := json.Marshal(nested)
	return encoded
}

// PutMetadata stores value under key in metadata, cloning the value. It
// returns metadata unchanged when value is empty.
func PutMetadata(metadata map[string]json.RawMessage, key string, value json.RawMessage) map[string]json.RawMessage {
	if len(value) == 0 {
		return metadata
	}
	if metadata == nil {
		metadata = make(map[string]json.RawMessage)
	}
	metadata[key] = append(json.RawMessage(nil), value...)
	return metadata
}

// DecodeRole maps a wire role through table, labeling unknown roles with
// label in the error message.
func DecodeRole(role, label string, table map[string]llm.Role) (llm.Role, error) {
	if value, ok := table[role]; ok {
		return value, nil
	}
	return "", fmt.Errorf("unsupported %s role %q", label, role)
}

// DecodeStopReason maps a wire finish reason through table, returning
// StopReasonUnknown when the reason is not listed.
func DecodeStopReason(reason string, table map[string]llm.StopReason) llm.StopReason {
	if value, ok := table[reason]; ok {
		return value
	}
	return llm.StopReasonUnknown
}

// EncodeStopReason maps a canonical stop reason through table, labeling
// the error with label.
func EncodeStopReason(reason llm.StopReason, label string, table map[llm.StopReason]string) (string, error) {
	if value, ok := table[reason]; ok {
		return value, nil
	}
	return "", fmt.Errorf("unsupported canonical stop reason %q %s", reason, label)
}
