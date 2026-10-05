package translator

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"fmt"
	"net/http"
	"time"

	"github.com/phongsathornpt/kokekokkor/internal/application/upstream"
	"github.com/phongsathornpt/kokekokkor/internal/domain/llm"
	"github.com/phongsathornpt/kokekokkor/internal/domain/responsestate"
	openaiProtocol "github.com/phongsathornpt/kokekokkor/internal/protocol/openai"
)

type backgroundJob struct {
	cancel context.CancelFunc
	state  openaiProtocol.BackgroundResponseState
}

type backgroundResponsesWork func(context.Context) (upstream.Response, llm.Response, error)

func (r *Runtime) startBackgroundResponses(model string, plan responseStatePlan, work backgroundResponsesWork) (upstream.Response, error) {
	if plan.state == nil || !plan.state.Background {
		return upstream.Response{}, fmt.Errorf("background response requires background state")
	}
	if !plan.state.Store {
		return upstream.Response{}, fmt.Errorf("background response requires store=true")
	}

	id, err := newGatewayResponseID()
	if err != nil {
		return upstream.Response{}, err
	}
	state := openaiProtocol.BackgroundResponseState{
		ID:                 id,
		Model:              model,
		Status:             "queued",
		PreviousResponseID: plan.state.PreviousResponseID,
		ConversationID:     plan.state.ConversationID,
		Store:              true,
		CreatedAt:          time.Now().Unix(),
	}
	payload, err := openaiProtocol.EncodeBackgroundResponseState(state)
	if err != nil {
		return upstream.Response{}, err
	}
	if err := r.responseState.SaveResponse(context.Background(), id, responsestate.Record{
		Messages:    cloneStateMessages(plan.history),
		Continuable: false,
		Payload:     payload,
		Status:      state.Status,
		ExpiresAt:   time.Now().Add(responsestate.BackgroundRetention),
	}); err != nil {
		return upstream.Response{}, err
	}

	bgctx, cancel := context.WithTimeout(context.Background(), responsestate.BackgroundRetention)
	r.backgroundMu.Lock()
	if r.background == nil {
		r.background = make(map[string]backgroundJob)
	}
	r.background[id] = backgroundJob{cancel: cancel, state: state}
	r.backgroundMu.Unlock()

	go r.runBackgroundResponses(bgctx, id, plan, work)

	return upstream.Response{
		StatusCode: http.StatusOK,
		Header:     http.Header{"Content-Type": []string{"application/json"}},
		Body:       payload,
	}, nil
}

func (r *Runtime) runBackgroundResponses(ctx context.Context, id string, plan responseStatePlan, work backgroundResponsesWork) {
	defer func() {
		r.backgroundMu.Lock()
		if job, ok := r.background[id]; ok {
			job.cancel()
			delete(r.background, id)
		}
		r.backgroundMu.Unlock()
	}()

	r.setBackgroundStatus(id, "in_progress", "")

	upstreamResponse, response, err := work(ctx)
	if ctx.Err() != nil {
		r.setBackgroundStatus(id, "failed", ctx.Err().Error())
		return
	}
	if err != nil {
		r.setBackgroundStatus(id, "failed", err.Error())
		return
	}
	if upstreamResponse.StatusCode < 200 || upstreamResponse.StatusCode >= 300 {
		r.setBackgroundStatus(id, "failed", upstream.ErrorMessage(upstreamResponse.Body, upstreamResponse.StatusCode))
		return
	}

	job, ok := r.claimBackgroundJob(id)
	if !ok {
		return
	}
	job.cancel()
	response.ID = id
	response.PreviousResponseID = plan.state.PreviousResponseID
	response.ConversationID = plan.state.ConversationID
	response.Background = true
	response.Store = true
	if err := r.persistResponsesState(context.Background(), plan, response); err != nil {
		payload, encodeErr := openaiProtocol.EncodeBackgroundResponseState(openaiProtocol.BackgroundResponseState{
			ID:                 id,
			Model:              job.state.Model,
			Status:             "failed",
			PreviousResponseID: job.state.PreviousResponseID,
			ConversationID:     job.state.ConversationID,
			Store:              true,
			CreatedAt:          job.state.CreatedAt,
			ErrorMessage:       err.Error(),
		})
		if encodeErr == nil {
			record, loadErr := r.responseState.LoadResponse(context.Background(), id)
			if loadErr == nil {
				record.Payload = payload
				record.Status = "failed"
				record.Continuable = false
				if err := r.responseState.SaveResponse(context.Background(), id, record); err != nil {
					r.logger.Warn("persist failed background response", "response", id, "error", err)
				}
			}
		}
	}
}

func (r *Runtime) claimBackgroundJob(id string) (backgroundJob, bool) {
	r.backgroundMu.Lock()
	defer r.backgroundMu.Unlock()
	job, ok := r.background[id]
	if ok {
		delete(r.background, id)
	}
	return job, ok
}

func (r *Runtime) cancelBackgroundResponse(ctx context.Context, id string) (bool, error) {
	job, ok := r.claimBackgroundJob(id)
	if !ok {
		return false, nil
	}
	job.cancel()
	job.state.Status = "cancelled"
	payload, err := openaiProtocol.EncodeBackgroundResponseState(job.state)
	if err != nil {
		return true, err
	}
	record, err := r.responseState.LoadResponse(ctx, id)
	if err != nil {
		return true, err
	}
	record.Payload = payload
	record.Status = "cancelled"
	record.Continuable = false
	if record.ExpiresAt.IsZero() {
		record.ExpiresAt = time.Now().Add(responsestate.BackgroundRetention)
	}
	return true, r.responseState.SaveResponse(ctx, id, record)
}

func (r *Runtime) setBackgroundStatus(id, status, message string) {
	r.backgroundMu.Lock()
	job, ok := r.background[id]
	if ok {
		job.state.Status = status
		job.state.ErrorMessage = message
		r.background[id] = job
	}
	r.backgroundMu.Unlock()
	if !ok {
		return
	}
	payload, err := openaiProtocol.EncodeBackgroundResponseState(job.state)
	if err != nil {
		return
	}
	ctx := context.Background()
	record, err := r.responseState.LoadResponse(ctx, id)
	if err != nil {
		return
	}
	record.Payload = payload
	record.Status = status
	record.Continuable = false
	if err := r.responseState.SaveResponse(ctx, id, record); err != nil {
		r.logger.Warn("persist background response status", "response", id, "status", status, "error", err)
	}
}

func newGatewayResponseID() (string, error) {
	var raw [12]byte
	if _, err := rand.Read(raw[:]); err != nil {
		return "", fmt.Errorf("generate response id: %w", err)
	}
	return "resp_gateway_" + hex.EncodeToString(raw[:]), nil
}
