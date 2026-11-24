package usecase

import (
	"context"
	"errors"
	"testing"

	"github.com/phongsathornpt/kokekokkor/internal/domain/dto"
	"github.com/phongsathornpt/kokekokkor/internal/domain/entity"
	"github.com/phongsathornpt/kokekokkor/internal/domain/provider"
)

// fakeTranslator records the calls the gateway service makes so tests can
// assert the service never touches upstream when translation is rejected.
type fakeTranslator struct {
	supports      bool
	requestErr    error
	responseErr   error
	responseBody  []byte
	translateReqs int
	translateResp int
	gotOperation  string
	gotModel      string
}

func (f *fakeTranslator) TranslateRequest(_ context.Context, source, target provider.Protocol, operation, model string, body []byte) (dto.UpstreamRequest, error) {
	f.translateReqs++
	f.gotOperation = operation
	f.gotModel = model
	if f.requestErr != nil {
		return dto.UpstreamRequest{}, f.requestErr
	}
	return dto.UpstreamRequest{Method: "POST", Path: "/v1/" + string(target), Body: body}, nil
}

func (f *fakeTranslator) TranslateResponse(_ context.Context, _, _ provider.Protocol, _ string, _ []byte) ([]byte, error) {
	f.translateResp++
	if f.responseErr != nil {
		return nil, f.responseErr
	}
	return f.responseBody, nil
}

func (f *fakeTranslator) Supports(_, _ provider.Protocol, _ string) bool { return f.supports }

// fakeUpstream records upstream executions and returns a canned response.
type fakeUpstream struct {
	response dto.UpstreamResponse
	err      error
	calls    int
	gotModel string
}

func (f *fakeUpstream) Do(_ context.Context, target entity.Target, request dto.UpstreamRequest) (dto.UpstreamResponse, error) {
	f.calls++
	f.gotModel = target.ID
	if f.err != nil {
		return dto.UpstreamResponse{}, f.err
	}
	return f.response, nil
}

func testAttempt(source, target provider.Protocol) dto.GatewayAttempt {
	return dto.GatewayAttempt{
		Protocol:  source,
		Operation: "chat",
		TargetID:  "target-1",
		Target:    target,
		BaseURL:   "https://upstream.example",
		APIKey:    "k",
		Model:     "upstream-model",
		Header:    map[string][]string{"Authorization": {"Bearer k"}},
		Body:      []byte(`{"model":"client-model"}`),
	}
}

func TestExecuteAttemptRequiresCollaborators(t *testing.T) {
	var nilService *GatewayService
	if _, err := nilService.ExecuteAttempt(context.Background(), testAttempt(provider.ProtocolOpenAI, provider.ProtocolAnthropic)); !errors.Is(err, ErrGatewayTranslatorNotConfigured) {
		t.Fatalf("nil service err = %v, want ErrGatewayTranslatorNotConfigured", err)
	}

	translator := &fakeTranslator{supports: true}
	service := NewGatewayService(translator, nil)
	if _, err := service.ExecuteAttempt(context.Background(), testAttempt(provider.ProtocolOpenAI, provider.ProtocolAnthropic)); !errors.Is(err, ErrGatewayUpstreamNotConfigured) {
		t.Fatalf("missing upstream err = %v, want ErrGatewayUpstreamNotConfigured", err)
	}
	if translator.translateReqs != 0 {
		t.Errorf("translator called %d times with no upstream wired", translator.translateReqs)
	}
}

func TestExecuteAttemptRejectsSameProtocol(t *testing.T) {
	translator := &fakeTranslator{supports: true}
	upstream := &fakeUpstream{}
	service := NewGatewayService(translator, upstream)

	if _, err := service.ExecuteAttempt(context.Background(), testAttempt(provider.ProtocolOpenAI, provider.ProtocolOpenAI)); err == nil {
		t.Fatal("same-protocol attempt was accepted; handler must use the native fast path")
	}
	if translator.translateReqs != 0 || upstream.calls != 0 {
		t.Errorf("translator=%d upstream=%d, want 0/0", translator.translateReqs, upstream.calls)
	}
}

func TestExecuteAttemptRejectsUnsupportedOperation(t *testing.T) {
	translator := &fakeTranslator{supports: false}
	upstream := &fakeUpstream{}
	service := NewGatewayService(translator, upstream)

	if _, err := service.ExecuteAttempt(context.Background(), testAttempt(provider.ProtocolOpenAI, provider.ProtocolAnthropic)); err == nil {
		t.Fatal("unsupported operation was accepted")
	}
	if translator.translateReqs != 0 || upstream.calls != 0 {
		t.Errorf("translator=%d upstream=%d, want 0/0", translator.translateReqs, upstream.calls)
	}
}

func TestExecuteAttemptStopsWhenTranslateRequestFails(t *testing.T) {
	sentinel := errors.New("decode failed")
	translator := &fakeTranslator{supports: true, requestErr: sentinel}
	upstream := &fakeUpstream{}
	service := NewGatewayService(translator, upstream)

	_, err := service.ExecuteAttempt(context.Background(), testAttempt(provider.ProtocolOpenAI, provider.ProtocolAnthropic))
	if !errors.Is(err, sentinel) {
		t.Fatalf("err = %v, want translate error", err)
	}
	if upstream.calls != 0 {
		t.Errorf("upstream called %d times after a translate failure", upstream.calls)
	}
}

func TestExecuteAttemptPassesThroughNon2xxWithoutTranslation(t *testing.T) {
	for _, status := range []int{400, 404, 429, 500, 529} {
		t.Run(httpStatusLabel(status), func(t *testing.T) {
			translator := &fakeTranslator{supports: true, responseBody: []byte(`{"translated":true}`)}
			upstream := &fakeUpstream{response: dto.UpstreamResponse{
				StatusCode: status,
				Body:       []byte(`{"error":"upstream"}`),
			}}
			service := NewGatewayService(translator, upstream)

			response, err := service.ExecuteAttempt(context.Background(), testAttempt(provider.ProtocolOpenAI, provider.ProtocolAnthropic))
			if err != nil {
				t.Fatalf("ExecuteAttempt: %v", err)
			}
			if response.StatusCode != status {
				t.Errorf("status = %d, want %d", response.StatusCode, status)
			}
			if string(response.Body) != `{"error":"upstream"}` {
				t.Errorf("body = %q, want the raw upstream error body", response.Body)
			}
			if translator.translateResp != 0 {
				t.Errorf("TranslateResponse called %d times for a %d response", translator.translateResp, status)
			}
		})
	}
}

func TestExecuteAttemptTranslates2xxResponse(t *testing.T) {
	translator := &fakeTranslator{supports: true, responseBody: []byte(`{"translated":true}`)}
	upstream := &fakeUpstream{response: dto.UpstreamResponse{
		StatusCode: 200,
		Body:       []byte(`{"raw":true}`),
	}}
	service := NewGatewayService(translator, upstream)

	response, err := service.ExecuteAttempt(context.Background(), testAttempt(provider.ProtocolOpenAI, provider.ProtocolGemini))
	if err != nil {
		t.Fatalf("ExecuteAttempt: %v", err)
	}
	if string(response.Body) != `{"translated":true}` {
		t.Errorf("body = %q, want the translated body", response.Body)
	}
	if translator.translateReqs != 1 || translator.translateResp != 1 {
		t.Errorf("translate request/response calls = %d/%d, want 1/1", translator.translateReqs, translator.translateResp)
	}
	if translator.gotOperation != "chat" || translator.gotModel != "upstream-model" {
		t.Errorf("translator got operation=%q model=%q", translator.gotOperation, translator.gotModel)
	}
	if upstream.gotModel != "target-1" {
		t.Errorf("upstream target = %q, want target-1", upstream.gotModel)
	}
}

func TestExecuteAttemptPropagatesTranslateResponseFailure(t *testing.T) {
	sentinel := errors.New("encode failed")
	translator := &fakeTranslator{supports: true, responseErr: sentinel}
	upstream := &fakeUpstream{response: dto.UpstreamResponse{StatusCode: 200, Body: []byte(`{}`)}}
	service := NewGatewayService(translator, upstream)

	if _, err := service.ExecuteAttempt(context.Background(), testAttempt(provider.ProtocolOpenAI, provider.ProtocolAnthropic)); !errors.Is(err, sentinel) {
		t.Fatalf("err = %v, want translate-response error", err)
	}
}

func TestExecuteAttemptPropagatesUpstreamFailure(t *testing.T) {
	sentinel := errors.New("dial failed")
	translator := &fakeTranslator{supports: true}
	upstream := &fakeUpstream{err: sentinel}
	service := NewGatewayService(translator, upstream)

	if _, err := service.ExecuteAttempt(context.Background(), testAttempt(provider.ProtocolOpenAI, provider.ProtocolAnthropic)); !errors.Is(err, sentinel) {
		t.Fatalf("err = %v, want upstream error", err)
	}
	if translator.translateResp != 0 {
		t.Errorf("TranslateResponse called %d times after an upstream failure", translator.translateResp)
	}
}

func TestExecuteAttemptDefaultsEmptyTargetProtocol(t *testing.T) {
	translator := &fakeTranslator{supports: true, responseBody: []byte(`{}`)}
	upstream := &fakeUpstream{response: dto.UpstreamResponse{StatusCode: 200, Body: []byte(`{}`)}}
	service := NewGatewayService(translator, upstream)

	attempt := testAttempt(provider.ProtocolAnthropic, "")
	if _, err := service.ExecuteAttempt(context.Background(), attempt); err != nil {
		t.Fatalf("ExecuteAttempt: %v", err)
	}
	if upstream.calls != 1 {
		t.Errorf("upstream calls = %d, want 1 (empty target protocol defaults to openai)", upstream.calls)
	}
}

func httpStatusLabel(status int) string {
	switch status {
	case 400:
		return "400_bad_request"
	case 404:
		return "404_not_found"
	case 429:
		return "429_rate_limited"
	case 500:
		return "500_server_error"
	case 529:
		return "529_overloaded"
	default:
		return "other"
	}
}
