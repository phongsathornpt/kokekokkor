package handler

// wire.handler.go — Shared wire/transport (SSE, wire utils, WS, realtime bridge).
import (
	"bufio"
	"bytes"
	"context"
	"crypto/rand"
	"crypto/sha1"
	"crypto/tls"
	"encoding/base64"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"mime"
	"net"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"github.com/phongsathornpt/kokekokkor/internal/domain/llm"
)

const (
	maxLineBytes          = 4 << 20
	maxEventDataBytes     = 8 << 20
	sseScannerInitialSize = 64 << 10
)

var (
	sseScanBufPool = sync.Pool{
		New: func() any {
			buf := make([]byte, sseScannerInitialSize)
			return &buf
		},
	}
	sseEventBufPool = sync.Pool{
		New: func() any {
			return &bytes.Buffer{}
		},
	}
	sseEventPrefix = []byte("event: ")
	sseDataPrefix  = []byte("data: ")
	sseFieldEvent  = []byte("event")
	sseFieldData   = []byte("data")
)

// Decode parses an SSE stream and invokes emit for each completed event.
// event.Data is backed by a pooled buffer and is only valid during the emit call.
func Decode(r io.Reader, emit func(llm.Event) error) error {
	scanner := bufio.NewScanner(r)
	scanBufPtr := sseScanBufPool.Get().(*[]byte)
	scanner.Buffer(*scanBufPtr, maxLineBytes)
	defer func() {
		if cap(*scanBufPtr) <= maxLineBytes {
			sseScanBufPool.Put(scanBufPtr)
		}
	}()

	data := sseEventBufPool.Get().(*bytes.Buffer)
	data.Reset()
	defer func() {
		if data.Cap() <= maxEventDataBytes {
			data.Reset()
			sseEventBufPool.Put(data)
		}
	}()

	var eventName string
	flush := func() error {
		if eventName == "" && data.Len() == 0 {
			return nil
		}
		if err := emit(llm.Event{Name: eventName, Data: data.Bytes()}); err != nil {
			return err
		}
		eventName = ""
		data.Reset()
		return nil
	}

	for scanner.Scan() {
		line := bytes.TrimSuffix(scanner.Bytes(), []byte{'\r'})
		if len(line) == 0 {
			if err := flush(); err != nil {
				return err
			}
			continue
		}
		if line[0] == ':' {
			continue
		}

		field, value, found := bytes.Cut(line, []byte{':'})
		if !found {
			field = line
			value = nil
		} else if len(value) > 0 && value[0] == ' ' {
			value = value[1:]
		}

		switch {
		case bytes.Equal(field, sseFieldEvent):
			eventName = string(value)
		case bytes.Equal(field, sseFieldData):
			additional := len(value)
			if data.Len() != 0 {
				additional++
			}
			if data.Len()+additional > maxEventDataBytes {
				return fmt.Errorf("SSE event data exceeds %d byte limit", maxEventDataBytes)
			}
			if data.Len() != 0 {
				data.WriteByte('\n')
			}
			data.Write(value)
		}
	}
	if err := scanner.Err(); err != nil {
		return fmt.Errorf("scan SSE stream: %w", err)
	}
	return flush()
}

// Write serializes an SSE event into a single pooled buffer write so callers
// writing over an io.Pipe or HTTP flusher avoid multiple small writes per event.
func Write(w io.Writer, event llm.Event) error {
	buf := sseEventBufPool.Get().(*bytes.Buffer)
	buf.Reset()
	defer func() {
		if buf.Cap() <= maxEventDataBytes {
			buf.Reset()
			sseEventBufPool.Put(buf)
		}
	}()

	if event.Name != "" {
		buf.Write(sseEventPrefix)
		buf.WriteString(event.Name)
		buf.WriteByte('\n')
	}
	rem := event.Data
	for {
		idx := bytes.IndexByte(rem, '\n')
		buf.Write(sseDataPrefix)
		if idx < 0 {
			buf.Write(rem)
			buf.WriteByte('\n')
			break
		}
		buf.Write(rem[:idx])
		buf.WriteByte('\n')
		rem = rem[idx+1:]
	}
	buf.WriteByte('\n')
	_, err := w.Write(buf.Bytes())
	return err
}

// WriteJSON marshals payload and writes it as a single SSE event.
func WriteJSON(w io.Writer, name string, payload any) error {
	data, err := json.Marshal(payload)
	if err != nil {
		return err
	}
	return Write(w, llm.Event{Name: name, Data: data})
}

// Package wireutil consolidates the JSON wire-format helpers shared
// by the OpenAI, Anthropic, and Gemini protocol codecs: request
// model peeking, metadata passthrough, and value-table mappings
// between wire strings and the canonical LLM domain. Keeping these
// in one place prevents the per-protocol codecs from drifting apart
// on identical mechanics.
// maxPeekJSONDepth bounds PeekModel's nested-value skip depth. Payloads are
// already size-limited by MaxReplayBodyBytes, but depth is orthogonal: deeply
// nested `[` x 1M would otherwise need unbounded stack. Depth 64 covers real
// request shapes; deeper bodies fall back to empty model (verbatim replay).
const maxPeekJSONDepth = 64

const maxPeekKeyBytes = 64

// peekScratchPool reuses the read buffer for PeekModel so every proxied
// request does not allocate a fresh 4 KiB scratch slice.
var peekScratchPool = sync.Pool{
	New: func() any {
		buffer := make([]byte, 4096)
		return &buffer
	},
}

// PeekModel resolves a model carried in the request query string when
// queryParam is non-empty, then peeks at the top-level JSON "model"
// field while restoring the original body bytes so the request can be
// replayed verbatim downstream.
//
// It reads only until the model value (or the end of the top-level object)
// is reached and scans bytes without encoding/json token allocation. Large
// payloads such as a long messages array before "model" therefore cost a
// linear byte scan rather than decoding every token in the body.
func PeekModel(r *http.Request, queryParam string) string {
	if r == nil {
		return ""
	}
	if queryParam != "" && r.URL != nil && r.URL.RawQuery != "" {
		if model := strings.TrimSpace(r.URL.Query().Get(queryParam)); model != "" {
			return model
		}
	}
	if r.Body == nil {
		return ""
	}
	if !isJSONMediaType(r.Header.Get("Content-Type")) {
		return ""
	}

	original := r.Body
	scratchPtr := peekScratchPool.Get().(*[]byte)
	defer peekScratchPool.Put(scratchPtr)
	scratch := *scratchPtr

	var scanner modelPeekScanner
	var captured []byte
	readSize := 512
	for !scanner.done && int64(len(captured)) < MaxReplayBodyBytes {
		remaining := MaxReplayBodyBytes - int64(len(captured))
		if int64(readSize) > remaining {
			readSize = int(remaining)
		}
		if readSize > len(scratch) {
			readSize = len(scratch)
		}
		n, err := original.Read(scratch[:readSize])
		if n > 0 {
			captured = append(captured, scratch[:n]...)
			scanner.feed(scratch[:n])
		}
		if err != nil {
			break
		}
		if readSize < len(scratch) {
			readSize = len(scratch)
		}
		if !scanner.done && r.ContentLength > int64(cap(captured)) && r.ContentLength <= 1<<20 {
			// The model field is commonly serialized after the messages
			// array; once the first chunk did not contain it, reserve the
			// declared body size once instead of repeatedly regrowing.
			grown := make([]byte, len(captured), int(r.ContentLength))
			copy(grown, captured)
			captured = grown
		}
	}

	if len(captured) > 0 {
		r.Body = &peekReplayBody{
			prefix: captured,
			rest:   original,
			closer: original,
		}
	}
	return scanner.model
}

func isJSONMediaType(contentType string) bool {
	if contentType == "" || contentType == "application/json" {
		return true
	}
	mediaType, _, err := mime.ParseMediaType(contentType)
	return err == nil && (mediaType == "application/json" || strings.HasSuffix(mediaType, "+json"))
}

type peekState uint8

const (
	peekStateStart peekState = iota
	peekStateKeyOrEnd
	peekStateKey
	peekStateKeyString
	peekStateColon
	peekStateValue
	peekStateTopString
	peekStateModelValueStart
	peekStateModelString
	peekStateNested
	peekStatePrimitive
	peekStateAfterValue
)

const (
	nestedObjectKeyOrEnd uint8 = iota
	nestedObjectKey
	nestedObjectColon
	nestedObjectValue
	nestedObjectCommaOrEnd
	nestedArrayValueOrEnd
	nestedArrayValue
	nestedArrayCommaOrEnd
)

const (
	numberStateStart uint8 = iota
	numberStateMinus
	numberStateZero
	numberStateInt
	numberStateDot
	numberStateFrac
	numberStateExp
	numberStateExpSign
	numberStateExpDigits
	numberStateInvalid
)

type peekNestedFrame struct {
	state uint8
}

type modelPeekScanner struct {
	state   peekState
	stack   [maxPeekJSONDepth + 1]peekNestedFrame
	stackAt int

	escaped  bool
	uHexLeft uint8

	keyBuf      [maxPeekKeyBytes]byte
	keyLen      int
	keyOverflow bool
	keyHasEsc   bool
	modelKey    bool

	modelBuf    []byte
	modelHasEsc bool

	primBuf         [8]byte
	primLen         int
	primOverflow    bool
	primKind        byte
	numberState     uint8
	primitiveReturn peekState

	nestedString bool

	done  bool
	model string
}

func (s *modelPeekScanner) finish(model string) {
	s.done = true
	s.model = model
}

func (s *modelPeekScanner) pushNestedFrame(state uint8) bool {
	if s.stackAt >= len(s.stack) {
		return false
	}
	s.stack[s.stackAt] = peekNestedFrame{state: state}
	s.stackAt++
	s.state = peekStateNested
	return true
}

func (s *modelPeekScanner) popNestedFrame() {
	s.stackAt--
	if s.stackAt == 0 {
		s.state = peekStateAfterValue
	}
}

func (s *modelPeekScanner) beginPrimitive(c byte, returnState peekState) {
	s.primKind = c
	s.primBuf[0] = c
	s.primLen = 1
	s.primOverflow = false
	s.primitiveReturn = returnState
	if c == 't' || c == 'f' || c == 'n' {
		s.numberState = 0
	} else {
		s.primKind = '#'
		s.numberState = numberStateStart
		s.advanceNumber(c)
	}
	s.state = peekStatePrimitive
}

func (s *modelPeekScanner) advanceNumber(c byte) {
	switch s.numberState {
	case numberStateStart:
		switch {
		case c == '-':
			s.numberState = numberStateMinus
		case c == '0':
			s.numberState = numberStateZero
		case c >= '1' && c <= '9':
			s.numberState = numberStateInt
		default:
			s.numberState = numberStateInvalid
		}
	case numberStateMinus:
		switch {
		case c == '0':
			s.numberState = numberStateZero
		case c >= '1' && c <= '9':
			s.numberState = numberStateInt
		default:
			s.numberState = numberStateInvalid
		}
	case numberStateZero:
		switch c {
		case '.':
			s.numberState = numberStateDot
		case 'e', 'E':
			s.numberState = numberStateExp
		default:
			s.numberState = numberStateInvalid
		}
	case numberStateInt:
		switch {
		case c >= '0' && c <= '9':
		case c == '.':
			s.numberState = numberStateDot
		case c == 'e' || c == 'E':
			s.numberState = numberStateExp
		default:
			s.numberState = numberStateInvalid
		}
	case numberStateDot:
		if c >= '0' && c <= '9' {
			s.numberState = numberStateFrac
		} else {
			s.numberState = numberStateInvalid
		}
	case numberStateFrac:
		switch {
		case c >= '0' && c <= '9':
		case c == 'e' || c == 'E':
			s.numberState = numberStateExp
		default:
			s.numberState = numberStateInvalid
		}
	case numberStateExp:
		switch {
		case c == '+' || c == '-':
			s.numberState = numberStateExpSign
		case c >= '0' && c <= '9':
			s.numberState = numberStateExpDigits
		default:
			s.numberState = numberStateInvalid
		}
	case numberStateExpSign:
		if c >= '0' && c <= '9' {
			s.numberState = numberStateExpDigits
		} else {
			s.numberState = numberStateInvalid
		}
	case numberStateExpDigits:
		if c < '0' || c > '9' {
			s.numberState = numberStateInvalid
		}
	default:
		s.numberState = numberStateInvalid
	}
}

func (s *modelPeekScanner) consumeNestedValue(c byte) bool {
	switch {
	case c == '"':
		s.nestedString = true
		s.escaped = false
		s.uHexLeft = 0
		return true
	case c == '{':
		return s.pushNestedFrame(nestedObjectKeyOrEnd)
	case c == '[':
		return s.pushNestedFrame(nestedArrayValueOrEnd)
	case c == 't' || c == 'f' || c == 'n' || c == '-' || (c >= '0' && c <= '9'):
		s.beginPrimitive(c, peekStateNested)
		return true
	default:
		return false
	}
}

func (s *modelPeekScanner) advanceSkippedString(c byte) (closed bool, ok bool) {
	if s.uHexLeft > 0 {
		if !isHexDigit(c) {
			return false, false
		}
		s.uHexLeft--
		return false, true
	}
	if s.escaped {
		s.escaped = false
		switch c {
		case '"', '\\', '/', 'b', 'f', 'n', 'r', 't':
			return false, true
		case 'u':
			s.uHexLeft = 4
			return false, true
		default:
			return false, false
		}
	}
	if c < 0x20 {
		return false, false
	}
	switch c {
	case '\\':
		s.escaped = true
		return false, true
	case '"':
		return true, true
	default:
		return false, true
	}
}

func isHexDigit(c byte) bool {
	return (c >= '0' && c <= '9') || (c >= 'a' && c <= 'f') || (c >= 'A' && c <= 'F')
}

func (s *modelPeekScanner) feed(data []byte) {
	for i := 0; i < len(data) && !s.done; {
		c := data[i]
		switch s.state {
		case peekStateStart:
			if isJSONSpace(c) {
				i++
				continue
			}
			if c != '{' {
				s.finish("")
				return
			}
			s.state = peekStateKeyOrEnd
			i++
		case peekStateKeyOrEnd, peekStateKey:
			if isJSONSpace(c) {
				i++
				continue
			}
			if s.state == peekStateKeyOrEnd && c == '}' {
				s.finish("")
				return
			}
			if c != '"' {
				s.finish("")
				return
			}
			s.keyLen = 0
			s.keyOverflow = false
			s.keyHasEsc = false
			s.modelKey = false
			s.escaped = false
			s.uHexLeft = 0
			s.state = peekStateKeyString
			i++
		case peekStateKeyString:
			if s.uHexLeft > 0 {
				if !isHexDigit(c) {
					s.finish("")
					return
				}
				s.uHexLeft--
				s.appendKey(c)
				i++
				continue
			}
			if s.escaped {
				s.escaped = false
				switch c {
				case '"', '\\', '/', 'b', 'f', 'n', 'r', 't':
					s.appendKey(c)
					i++
				case 'u':
					s.uHexLeft = 4
					s.appendKey(c)
					i++
				default:
					s.finish("")
					return
				}
				continue
			}
			switch {
			case c == '\\':
				s.keyHasEsc = true
				s.appendKey(c)
				s.escaped = true
				i++
			case c == '"':
				isModel, ok := s.closedKeyIsModel()
				if !ok {
					s.finish("")
					return
				}
				s.modelKey = isModel
				s.state = peekStateColon
				i++
			case c < 0x20:
				s.finish("")
				return
			default:
				s.appendKey(c)
				i++
			}
		case peekStateColon:
			if isJSONSpace(c) {
				i++
				continue
			}
			if c != ':' {
				s.finish("")
				return
			}
			if s.modelKey {
				s.state = peekStateModelValueStart
			} else {
				s.state = peekStateValue
			}
			i++
		case peekStateValue:
			if isJSONSpace(c) {
				i++
				continue
			}
			s.escaped = false
			s.uHexLeft = 0
			s.nestedString = false
			switch {
			case c == '"':
				s.state = peekStateTopString
				i++
			case c == '{':
				if !s.pushNestedFrame(nestedObjectKeyOrEnd) {
					s.finish("")
					return
				}
				i++
			case c == '[':
				if !s.pushNestedFrame(nestedArrayValueOrEnd) {
					s.finish("")
					return
				}
				i++
			case c == 't' || c == 'f' || c == 'n' || c == '-' || (c >= '0' && c <= '9'):
				s.beginPrimitive(c, peekStateAfterValue)
				i++
			default:
				s.finish("")
				return
			}
		case peekStateTopString:
			for i < len(data) {
				closed, ok := s.advanceSkippedString(data[i])
				if !ok {
					s.finish("")
					return
				}
				i++
				if closed {
					s.state = peekStateAfterValue
					break
				}
			}
		case peekStateModelValueStart:
			if isJSONSpace(c) {
				i++
				continue
			}
			if c != '"' {
				s.finish("")
				return
			}
			s.modelBuf = s.modelBuf[:0]
			s.modelHasEsc = false
			s.escaped = false
			s.uHexLeft = 0
			s.state = peekStateModelString
			i++
		case peekStateModelString:
			if len(s.modelBuf) >= 4096 {
				s.finish("")
				return
			}
			if s.escaped {
				s.modelBuf = append(s.modelBuf, c)
				s.escaped = false
				i++
				continue
			}
			switch {
			case c == '\\':
				s.modelHasEsc = true
				s.modelBuf = append(s.modelBuf, c)
				s.escaped = true
				i++
			case c == '"':
				model, ok := decodePeekString(s.modelBuf, s.modelHasEsc)
				if !ok {
					s.finish("")
					return
				}
				s.finish(model)
				return
			case c < 0x20:
				s.finish("")
				return
			default:
				s.modelBuf = append(s.modelBuf, c)
				i++
			}
		case peekStateNested:
			if s.nestedString {
				for i < len(data) {
					closed, ok := s.advanceSkippedString(data[i])
					if !ok {
						s.finish("")
						return
					}
					i++
					if closed {
						s.nestedString = false
						break
					}
				}
				continue
			}
			if s.stackAt == 0 {
				s.finish("")
				return
			}
			frame := &s.stack[s.stackAt-1]
			switch frame.state {
			case nestedObjectKeyOrEnd, nestedObjectKey:
				if isJSONSpace(c) {
					i++
					continue
				}
				if frame.state == nestedObjectKeyOrEnd && c == '}' {
					s.popNestedFrame()
					i++
					continue
				}
				if c != '"' {
					s.finish("")
					return
				}
				frame.state = nestedObjectColon
				s.nestedString = true
				s.escaped = false
				s.uHexLeft = 0
				i++
			case nestedObjectColon:
				if isJSONSpace(c) {
					i++
					continue
				}
				if c != ':' {
					s.finish("")
					return
				}
				frame.state = nestedObjectValue
				i++
			case nestedObjectValue:
				if isJSONSpace(c) {
					i++
					continue
				}
				frame.state = nestedObjectCommaOrEnd
				if !s.consumeNestedValue(c) {
					s.finish("")
					return
				}
				i++
			case nestedObjectCommaOrEnd:
				if isJSONSpace(c) {
					i++
					continue
				}
				switch c {
				case ',':
					frame.state = nestedObjectKey
					i++
				case '}':
					s.popNestedFrame()
					i++
				default:
					s.finish("")
					return
				}
			case nestedArrayValueOrEnd:
				if isJSONSpace(c) {
					i++
					continue
				}
				if c == ']' {
					s.popNestedFrame()
					i++
					continue
				}
				frame.state = nestedArrayCommaOrEnd
				if !s.consumeNestedValue(c) {
					s.finish("")
					return
				}
				i++
			case nestedArrayValue:
				if isJSONSpace(c) {
					i++
					continue
				}
				frame.state = nestedArrayCommaOrEnd
				if !s.consumeNestedValue(c) {
					s.finish("")
					return
				}
				i++
			case nestedArrayCommaOrEnd:
				if isJSONSpace(c) {
					i++
					continue
				}
				switch c {
				case ',':
					frame.state = nestedArrayValue
					i++
				case ']':
					s.popNestedFrame()
					i++
				default:
					s.finish("")
					return
				}
			default:
				s.finish("")
				return
			}
		case peekStatePrimitive:
			if isJSONTokenDelimiter(c) {
				if !s.validPrimitive() {
					s.finish("")
					return
				}
				s.state = s.primitiveReturn
				continue
			}
			if s.primKind == '#' {
				s.advanceNumber(c)
				if s.numberState == numberStateInvalid {
					s.finish("")
					return
				}
				i++
				continue
			}
			if c < 'a' || c > 'z' {
				s.finish("")
				return
			}
			if s.primLen < len(s.primBuf) {
				s.primBuf[s.primLen] = c
				s.primLen++
			} else {
				s.primOverflow = true
			}
			i++
		case peekStateAfterValue:
			if isJSONSpace(c) {
				i++
				continue
			}
			switch c {
			case ',':
				s.state = peekStateKey
				i++
			case '}':
				s.finish("")
				return
			default:
				s.finish("")
				return
			}
		}
	}
}

func (s *modelPeekScanner) appendKey(c byte) {
	if s.keyOverflow {
		return
	}
	if s.keyLen >= len(s.keyBuf) {
		s.keyOverflow = true
		return
	}
	s.keyBuf[s.keyLen] = c
	s.keyLen++
}

func (s *modelPeekScanner) closedKeyIsModel() (bool, bool) {
	if s.keyOverflow {
		return false, true
	}
	if !s.keyHasEsc {
		return s.keyLen == len("model") && string(s.keyBuf[:s.keyLen]) == "model", true
	}
	key, ok := decodePeekString(s.keyBuf[:s.keyLen], true)
	if !ok {
		return false, false
	}
	return key == "model", true
}

func (s *modelPeekScanner) validPrimitive() bool {
	if s.primKind == '#' {
		switch s.numberState {
		case numberStateZero, numberStateInt, numberStateFrac, numberStateExpDigits:
			return true
		default:
			return false
		}
	}
	if s.primOverflow {
		return false
	}
	token := s.primBuf[:s.primLen]
	switch s.primKind {
	case 't':
		return string(token) == "true"
	case 'f':
		return string(token) == "false"
	case 'n':
		return string(token) == "null"
	default:
		return false
	}
}

func decodePeekString(raw []byte, hasEscapes bool) (string, bool) {
	if !hasEscapes {
		if utf8.Valid(raw) {
			return string(raw), true
		}
		return string([]rune(string(raw))), true
	}
	quoted := make([]byte, 0, len(raw)+2)
	quoted = append(quoted, '"')
	quoted = append(quoted, raw...)
	quoted = append(quoted, '"')
	var decoded string
	if err := json.Unmarshal(quoted, &decoded); err != nil {
		return "", false
	}
	return decoded, true
}

func isJSONSpace(c byte) bool {
	return c == ' ' || c == '\t' || c == '\n' || c == '\r'
}

func isJSONTokenDelimiter(c byte) bool {
	return isJSONSpace(c) || c == ',' || c == '}' || c == ']'
}

type peekReplayBody struct {
	prefix []byte
	offset int
	rest   io.Reader
	closer io.Closer
}

func (b *peekReplayBody) Read(p []byte) (int, error) {
	if b.offset < len(b.prefix) {
		n := copy(p, b.prefix[b.offset:])
		b.offset += n
		if b.offset < len(b.prefix) || n == len(p) {
			return n, nil
		}
		if b.rest == nil {
			return n, io.EOF
		}
		more, err := b.rest.Read(p[n:])
		return n + more, err
	}
	if b.rest == nil {
		return 0, io.EOF
	}
	return b.rest.Read(p)
}

func (b *peekReplayBody) Close() error {
	b.prefix = nil
	if b.closer != nil {
		return b.closer.Close()
	}
	return nil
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
	object, err := unmarshalObject(data)
	if err != nil {
		return nil, err
	}
	return stripKnown(object, known...), nil
}

// MetadataFromObject splits one already-decoded top-level object into the
// unknown top-level keys plus the unknown nested keys of fields. Callers
// that need both top-level and nested extras should decode once and use
// this instead of calling TopLevelMetadata/NestedExtras separately, which
// would re-parse the same body on every call.
func MetadataFromObject(object map[string]json.RawMessage, known []string, nested map[string][]string) (map[string]json.RawMessage, error) {
	if object == nil {
		return nil, nil
	}
	metadata := make(map[string]json.RawMessage)
	knownSet := make(map[string]struct{}, len(known))
	for _, key := range known {
		knownSet[key] = struct{}{}
	}
	for key, value := range object {
		if _, skip := knownSet[key]; skip {
			continue
		}
		if _, isNested := nested[key]; isNested {
			continue
		}
		metadata[key] = CloneRaw(value)
	}
	for field, keep := range nested {
		raw, ok := object[field]
		if !ok {
			continue
		}
		nestedObject, err := unmarshalObject(raw)
		if err != nil {
			if len(raw) != 0 {
				metadata[field] = CloneRaw(raw)
			}
			continue
		}
		for _, key := range keep {
			delete(nestedObject, key)
		}
		if len(nestedObject) == 0 {
			continue
		}
		encoded, err := json.Marshal(nestedObject)
		if err != nil {
			return nil, err
		}
		metadata[fieldKey(field)] = encoded
	}
	return stripKnown(metadata), nil
}

// fieldKey maps a nested wire field to its metadata namespaced key.
func fieldKey(field string) string {
	switch field {
	case "generationConfig":
		return "gemini.generationConfig"
	case "toolConfig":
		return "gemini.toolConfig"
	case "usageMetadata":
		return "gemini.usageMetadata"
	default:
		return field
	}
}

func unmarshalObject(data []byte) (map[string]json.RawMessage, error) {
	if len(data) == 0 {
		return nil, nil
	}
	var object map[string]json.RawMessage
	if err := json.Unmarshal(data, &object); err != nil {
		return nil, err
	}
	return object, nil
}

func stripKnown(object map[string]json.RawMessage, known ...string) map[string]json.RawMessage {
	for _, key := range known {
		delete(object, key)
	}
	if len(object) == 0 {
		return nil
	}
	return object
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

const DefaultMaxMessageBytes int64 = 1 << 20

const (
	opContinuation = byte(0x0)
	opText         = byte(0x1)
	opBinary       = byte(0x2)
	opClose        = byte(0x8)
	opPing         = byte(0x9)
	opPong         = byte(0xA)
)

var ErrClosed = errors.New("websocket closed")

type Conn struct {
	conn      net.Conn
	reader    *bufio.Reader
	writer    *bufio.Writer
	client    bool
	maxBytes  int64
	writeMu   sync.Mutex
	closed    bool
	closeOnce sync.Once
}

func NewConn(conn net.Conn, reader *bufio.Reader, writer *bufio.Writer, client bool) *Conn {
	if reader == nil {
		reader = bufio.NewReader(conn)
	}
	if writer == nil {
		writer = bufio.NewWriter(conn)
	}
	return &Conn{conn: conn, reader: reader, writer: writer, client: client, maxBytes: DefaultMaxMessageBytes}
}

func (c *Conn) SetMaxMessageBytes(limit int64) {
	if limit > 0 {
		c.maxBytes = limit
	}
}

func (c *Conn) ReadText(ctx context.Context) ([]byte, error) {
	if err := c.applyReadDeadline(ctx); err != nil {
		return nil, err
	}
	var message bytes.Buffer
	fragmented := false

	for {
		fin, opcode, payload, err := c.readFrame()
		if err != nil {
			return nil, err
		}
		switch opcode {
		case opPing:
			if err := c.writeControlFrame(ctx, opPong, payload); err != nil {
				return nil, err
			}
			continue
		case opPong:
			continue
		case opClose:
			_ = c.writeControlFrame(ctx, opClose, payload)
			return nil, ErrClosed
		case opBinary:
			return nil, errors.New("binary websocket messages are not supported")
		case opText:
			if fragmented {
				return nil, errors.New("new text frame received during fragmented message")
			}
			if fin {
				if int64(len(payload)) > c.maxBytes {
					return nil, fmt.Errorf("websocket message exceeds %d byte limit", c.maxBytes)
				}
				return payload, nil
			}
			if err := c.appendPayload(&message, payload); err != nil {
				return nil, err
			}
			fragmented = true
		case opContinuation:
			if !fragmented {
				return nil, errors.New("unexpected websocket continuation frame")
			}
			if err := c.appendPayload(&message, payload); err != nil {
				return nil, err
			}
			if fin {
				return message.Bytes(), nil
			}
		default:
			return nil, fmt.Errorf("unsupported websocket opcode 0x%x", opcode)
		}
	}
}

func (c *Conn) WriteText(ctx context.Context, payload []byte) error {
	if int64(len(payload)) > c.maxBytes {
		return fmt.Errorf("websocket message exceeds %d byte limit", c.maxBytes)
	}
	c.writeMu.Lock()
	defer c.writeMu.Unlock()
	if c.closed {
		return ErrClosed
	}
	if err := c.applyWriteDeadline(ctx); err != nil {
		return err
	}
	return c.writeFrameLocked(true, opText, payload)
}

func (c *Conn) Close() error {
	var closeErr error
	c.closeOnce.Do(func() {
		// Interrupt any in-flight write before waiting on writeMu.
		_ = c.conn.SetWriteDeadline(time.Now().Add(time.Second))
		c.writeMu.Lock()
		c.closed = true
		_ = c.conn.SetWriteDeadline(time.Now().Add(time.Second))
		_ = c.writeFrameLocked(true, opClose, nil)
		c.writeMu.Unlock()
		closeErr = c.conn.Close()
	})
	return closeErr
}

const controlFrameWriteTimeout = 5 * time.Second

func (c *Conn) writeControlFrame(ctx context.Context, opcode byte, payload []byte) error {
	c.writeMu.Lock()
	defer c.writeMu.Unlock()
	if c.closed {
		return ErrClosed
	}
	deadline := time.Now().Add(controlFrameWriteTimeout)
	if ctxDeadline, ok := ctx.Deadline(); ok && ctxDeadline.Before(deadline) {
		deadline = ctxDeadline
	}
	if err := c.conn.SetWriteDeadline(deadline); err != nil {
		return err
	}
	return c.writeFrameLocked(true, opcode, payload)
}

func (c *Conn) appendPayload(dst *bytes.Buffer, payload []byte) error {
	if int64(dst.Len()+len(payload)) > c.maxBytes {
		return fmt.Errorf("websocket message exceeds %d byte limit", c.maxBytes)
	}
	_, _ = dst.Write(payload)
	return nil
}

func (c *Conn) readFrame() (bool, byte, []byte, error) {
	var header [2]byte
	if _, err := io.ReadFull(c.reader, header[:]); err != nil {
		return false, 0, nil, err
	}
	if header[0]&0x70 != 0 {
		return false, 0, nil, errors.New("websocket RSV bits are not supported")
	}
	fin := header[0]&0x80 != 0
	opcode := header[0] & 0x0f
	masked := header[1]&0x80 != 0
	if c.client && masked {
		return false, 0, nil, errors.New("server websocket frame must not be masked")
	}
	if !c.client && !masked {
		return false, 0, nil, errors.New("client websocket frame must be masked")
	}

	length := uint64(header[1] & 0x7f)
	switch length {
	case 126:
		var raw [2]byte
		if _, err := io.ReadFull(c.reader, raw[:]); err != nil {
			return false, 0, nil, err
		}
		length = uint64(binary.BigEndian.Uint16(raw[:]))
	case 127:
		var raw [8]byte
		if _, err := io.ReadFull(c.reader, raw[:]); err != nil {
			return false, 0, nil, err
		}
		length = binary.BigEndian.Uint64(raw[:])
		if length>>63 != 0 {
			return false, 0, nil, errors.New("invalid websocket frame length")
		}
	}
	if opcode >= 0x8 {
		if !fin || length > 125 {
			return false, 0, nil, errors.New("invalid websocket control frame")
		}
	}
	if length > uint64(c.maxBytes) {
		return false, 0, nil, fmt.Errorf("websocket frame exceeds %d byte limit", c.maxBytes)
	}

	var mask [4]byte
	if masked {
		if _, err := io.ReadFull(c.reader, mask[:]); err != nil {
			return false, 0, nil, err
		}
	}
	payload := make([]byte, int(length))
	if _, err := io.ReadFull(c.reader, payload); err != nil {
		return false, 0, nil, err
	}
	if masked {
		for i := range payload {
			payload[i] ^= mask[i%4]
		}
	}
	return fin, opcode, payload, nil
}

func (c *Conn) writeFrameLocked(fin bool, opcode byte, payload []byte) error {
	first := opcode
	if fin {
		first |= 0x80
	}
	if err := c.writer.WriteByte(first); err != nil {
		return err
	}

	masked := c.client
	maskBit := byte(0)
	if masked {
		maskBit = 0x80
	}
	length := len(payload)
	switch {
	case length < 126:
		if err := c.writer.WriteByte(maskBit | byte(length)); err != nil {
			return err
		}
	case length <= 0xffff:
		if err := c.writer.WriteByte(maskBit | 126); err != nil {
			return err
		}
		var raw [2]byte
		binary.BigEndian.PutUint16(raw[:], uint16(length))
		if _, err := c.writer.Write(raw[:]); err != nil {
			return err
		}
	default:
		if err := c.writer.WriteByte(maskBit | 127); err != nil {
			return err
		}
		var raw [8]byte
		binary.BigEndian.PutUint64(raw[:], uint64(length))
		if _, err := c.writer.Write(raw[:]); err != nil {
			return err
		}
	}

	if masked {
		var mask [4]byte
		if _, err := rand.Read(mask[:]); err != nil {
			return fmt.Errorf("generate websocket mask: %w", err)
		}
		if _, err := c.writer.Write(mask[:]); err != nil {
			return err
		}
		// Mask chunk-wise into a small stack buffer instead of
		// duplicating the whole payload up front. bufio.Writer may
		// retain the written slice until Flush, so the caller's
		// payload must never be mutated in place.
		var chunk [32 << 10]byte
		for start := 0; start < len(payload); {
			end := start + len(chunk)
			if end > len(payload) {
				end = len(payload)
			}
			window := chunk[:end-start]
			for i, b := range payload[start:end] {
				window[i] = b ^ mask[(start+i)%4]
			}
			if _, err := c.writer.Write(window); err != nil {
				return err
			}
			start = end
		}
	} else if _, err := c.writer.Write(payload); err != nil {
		return err
	}
	return c.writer.Flush()
}

func (c *Conn) applyReadDeadline(ctx context.Context) error {
	if deadline, ok := ctx.Deadline(); ok {
		return c.conn.SetReadDeadline(deadline)
	}
	return c.conn.SetReadDeadline(time.Time{})
}

func (c *Conn) applyWriteDeadline(ctx context.Context) error {
	if deadline, ok := ctx.Deadline(); ok {
		return c.conn.SetWriteDeadline(deadline)
	}
	return c.conn.SetWriteDeadline(time.Time{})
}

const websocketGUID = "258EAFA5-E914-47DA-95CA-C5AB0DC85B11"

func Accept(w http.ResponseWriter, r *http.Request) (*Conn, error) {
	if r == nil || r.Method != http.MethodGet {
		return nil, errors.New("websocket upgrade requires GET")
	}
	if !headerContainsToken(r.Header, "Connection", "upgrade") || !strings.EqualFold(strings.TrimSpace(r.Header.Get("Upgrade")), "websocket") {
		return nil, errors.New("invalid websocket upgrade headers")
	}
	if r.Header.Get("Sec-WebSocket-Version") != "13" {
		return nil, errors.New("unsupported websocket version")
	}
	key := strings.TrimSpace(r.Header.Get("Sec-WebSocket-Key"))
	decoded, err := base64.StdEncoding.DecodeString(key)
	if err != nil || len(decoded) != 16 {
		return nil, errors.New("invalid Sec-WebSocket-Key")
	}

	hijacker, ok := w.(http.Hijacker)
	if !ok {
		return nil, errors.New("response writer does not support websocket hijacking")
	}
	conn, rw, err := hijacker.Hijack()
	if err != nil {
		return nil, fmt.Errorf("hijack websocket connection: %w", err)
	}
	accept := websocketAccept(key)
	if _, err := fmt.Fprintf(rw, "HTTP/1.1 101 Switching Protocols\r\nUpgrade: websocket\r\nConnection: Upgrade\r\nSec-WebSocket-Accept: %s\r\n\r\n", accept); err != nil {
		_ = conn.Close()
		return nil, err
	}
	if err := rw.Flush(); err != nil {
		_ = conn.Close()
		return nil, err
	}
	return NewConn(conn, rw.Reader, rw.Writer, false), nil
}

func Dial(ctx context.Context, rawURL string, header http.Header) (*Conn, *http.Response, error) {
	u, err := url.Parse(rawURL)
	if err != nil {
		return nil, nil, fmt.Errorf("parse websocket URL: %w", err)
	}
	if u.Scheme != "ws" && u.Scheme != "wss" {
		return nil, nil, fmt.Errorf("unsupported websocket scheme %q", u.Scheme)
	}
	if u.Host == "" {
		return nil, nil, errors.New("websocket URL is missing host")
	}

	dialer := net.Dialer{Timeout: 10 * time.Second, KeepAlive: 30 * time.Second}
	networkAddress := u.Host
	if _, _, splitErr := net.SplitHostPort(networkAddress); splitErr != nil {
		if u.Scheme == "wss" {
			networkAddress = net.JoinHostPort(u.Hostname(), "443")
		} else {
			networkAddress = net.JoinHostPort(u.Hostname(), "80")
		}
	}
	conn, err := dialer.DialContext(ctx, "tcp", networkAddress)
	if err != nil {
		return nil, nil, fmt.Errorf("dial websocket upstream: %w", err)
	}
	handshakeDeadline := time.Now().Add(15 * time.Second)
	if deadline, ok := ctx.Deadline(); ok && deadline.Before(handshakeDeadline) {
		handshakeDeadline = deadline
	}
	_ = conn.SetDeadline(handshakeDeadline)
	stopCancel := context.AfterFunc(ctx, func() {
		_ = conn.SetDeadline(time.Now())
	})
	defer stopCancel()

	if u.Scheme == "wss" {
		tlsConn := tls.Client(conn, &tls.Config{ServerName: u.Hostname(), MinVersion: tls.VersionTLS12})
		if err := tlsConn.HandshakeContext(ctx); err != nil {
			_ = conn.Close()
			return nil, nil, fmt.Errorf("websocket TLS handshake: %w", err)
		}
		conn = tlsConn
	}

	key, err := websocketKey()
	if err != nil {
		_ = conn.Close()
		return nil, nil, err
	}
	requestHeader := make(http.Header)
	for name, values := range header {
		for _, value := range values {
			requestHeader.Add(name, value)
		}
	}
	requestHeader.Set("Upgrade", "websocket")
	requestHeader.Set("Connection", "Upgrade")
	requestHeader.Set("Sec-WebSocket-Version", "13")
	requestHeader.Set("Sec-WebSocket-Key", key)

	req := &http.Request{Method: http.MethodGet, URL: u, Host: u.Host, Header: requestHeader}
	writer := bufio.NewWriter(conn)
	if err := req.Write(writer); err != nil {
		_ = conn.Close()
		return nil, nil, fmt.Errorf("write websocket handshake: %w", err)
	}
	if err := writer.Flush(); err != nil {
		_ = conn.Close()
		return nil, nil, fmt.Errorf("flush websocket handshake: %w", err)
	}

	reader := bufio.NewReader(conn)
	response, err := http.ReadResponse(reader, req)
	if err != nil {
		_ = conn.Close()
		return nil, nil, fmt.Errorf("read websocket handshake: %w", err)
	}
	if response.StatusCode != http.StatusSwitchingProtocols || !headerContainsToken(response.Header, "Connection", "upgrade") || !strings.EqualFold(strings.TrimSpace(response.Header.Get("Upgrade")), "websocket") {
		_ = conn.Close()
		return nil, response, fmt.Errorf("websocket upstream returned %s", response.Status)
	}
	if response.Header.Get("Sec-WebSocket-Accept") != websocketAccept(key) {
		_ = conn.Close()
		return nil, response, errors.New("invalid Sec-WebSocket-Accept")
	}
	stopCancel()
	_ = conn.SetDeadline(time.Time{})
	return NewConn(conn, reader, writer, true), response, nil
}

func websocketKey() (string, error) {
	var raw [16]byte
	if _, err := rand.Read(raw[:]); err != nil {
		return "", fmt.Errorf("generate Sec-WebSocket-Key: %w", err)
	}
	return base64.StdEncoding.EncodeToString(raw[:]), nil
}

func websocketAccept(key string) string {
	hash := sha1.Sum([]byte(key + websocketGUID))
	return base64.StdEncoding.EncodeToString(hash[:])
}

func headerContainsToken(header http.Header, name, want string) bool {
	for _, value := range header.Values(name) {
		for _, token := range strings.Split(value, ",") {
			if strings.EqualFold(strings.TrimSpace(token), want) {
				return true
			}
		}
	}
	return false
}
