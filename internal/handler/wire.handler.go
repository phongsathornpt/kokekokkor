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
	"github.com/phongsathornpt/kokekokkor/internal/domain/llm"
	"io"
	"mime"
	"net"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"time"
)

// ---- from sse.go ----
const maxLineBytes = 4 << 20
const maxEventDataBytes = 8 << 20

func Decode(r io.Reader, emit func(llm.Event) error) error {
	scanner := bufio.NewScanner(r)
	scanner.Buffer(make([]byte, 64<<10), maxLineBytes)

	var event llm.Event
	var data bytes.Buffer
	flush := func() error {
		if event.Name == "" && data.Len() == 0 {
			return nil
		}
		payload := append([]byte(nil), data.Bytes()...)
		if err := emit(llm.Event{Name: event.Name, Data: payload}); err != nil {
			return err
		}
		event = llm.Event{}
		data.Reset()
		return nil
	}

	for scanner.Scan() {
		line := strings.TrimSuffix(scanner.Text(), "\r")
		if line == "" {
			if err := flush(); err != nil {
				return err
			}
			continue
		}
		if strings.HasPrefix(line, ":") {
			continue
		}

		field, value, found := strings.Cut(line, ":")
		if !found {
			field = line
			value = ""
		} else if strings.HasPrefix(value, " ") {
			value = value[1:]
		}

		switch field {
		case "event":
			event.Name = value
		case "data":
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
			data.WriteString(value)
		}
	}
	if err := scanner.Err(); err != nil {
		return fmt.Errorf("scan SSE stream: %w", err)
	}
	return flush()
}

func Write(w io.Writer, event llm.Event) error {
	if event.Name != "" {
		if _, err := fmt.Fprintf(w, "event: %s\n", event.Name); err != nil {
			return err
		}
	}
	for _, line := range bytes.Split(event.Data, []byte{'\n'}) {
		if _, err := fmt.Fprintf(w, "data: %s\n", line); err != nil {
			return err
		}
	}
	_, err := io.WriteString(w, "\n")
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

// ---- from wireutil.go ----
// Package wireutil consolidates the JSON wire-format helpers shared
// by the OpenAI, Anthropic, and Gemini protocol codecs: request
// model peeking, metadata passthrough, and value-table mappings
// between wire strings and the canonical LLM domain. Keeping these
// in one place prevents the per-protocol codecs from drifting apart
// on identical mechanics.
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

// maxPeekJSONDepth bounds PeekModel's skip recursion. Payloads are already
// size-limited by MaxReplayBodyBytes, but depth is orthogonal: deeply nested
// `[` x 1M would otherwise recurse per level. Depth 64 covers real request
// shapes; deeper bodies fall back to empty model (verbatim replay).
var errPeekJSONTooDeep = errors.New("request JSON exceeds peek depth limit")

const maxPeekJSONDepth = 64

func skipJSONValue(decoder *json.Decoder) error {
	return skipJSONValueDepth(decoder, 0)
}

func skipJSONValueDepth(decoder *json.Decoder, depth int) error {
	if depth > maxPeekJSONDepth {
		return errPeekJSONTooDeep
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
			if err := skipJSONValueDepth(decoder, depth+1); err != nil {
				return err
			}
		}
		_, err = decoder.Token()
		return err
	case '[':
		for decoder.More() {
			if err := skipJSONValueDepth(decoder, depth+1); err != nil {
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

// ---- from ws_conn.go ----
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
			if err := c.writeFrame(true, opPong, payload); err != nil {
				return nil, err
			}
			continue
		case opPong:
			continue
		case opClose:
			_ = c.writeFrame(true, opClose, payload)
			return nil, ErrClosed
		case opBinary:
			return nil, errors.New("binary websocket messages are not supported")
		case opText:
			if fragmented {
				return nil, errors.New("new text frame received during fragmented message")
			}
			if err := c.appendPayload(&message, payload); err != nil {
				return nil, err
			}
			if fin {
				return message.Bytes(), nil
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
	if err := c.applyWriteDeadline(ctx); err != nil {
		return err
	}
	return c.writeFrame(true, opText, payload)
}

func (c *Conn) Close() error {
	var closeErr error
	c.closeOnce.Do(func() {
		_ = c.conn.SetWriteDeadline(time.Now().Add(time.Second))
		_ = c.writeFrame(true, opClose, nil)
		closeErr = c.conn.Close()
	})
	return closeErr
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

func (c *Conn) writeFrame(fin bool, opcode byte, payload []byte) error {
	c.writeMu.Lock()
	defer c.writeMu.Unlock()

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

// ---- from ws_handshake.go ----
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
	if u.Scheme == "wss" {
		tlsConn := tls.Client(conn, &tls.Config{ServerName: u.Hostname(), MinVersion: tls.VersionTLS12})
		if deadline, ok := ctx.Deadline(); ok {
			_ = tlsConn.SetDeadline(deadline)
		}
		if err := tlsConn.HandshakeContext(ctx); err != nil {
			_ = conn.Close()
			return nil, nil, fmt.Errorf("websocket TLS handshake: %w", err)
		}
		_ = tlsConn.SetDeadline(time.Time{})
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
