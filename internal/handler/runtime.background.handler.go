package handler

// runtime.background.handler.go — background response jobs: registration,
// the worker goroutine, cancellation, and status updates.

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"fmt"
	"net/http"
	"time"

	"github.com/phongsathornpt/kokekokkor/internal/domain/dto"
	"github.com/phongsathornpt/kokekokkor/internal/domain/llm"
	"github.com/phongsathornpt/kokekokkor/internal/domain/provider"
	"github.com/phongsathornpt/kokekokkor/internal/domain/responsestate"
)

type backgroundJob struct {
	cancel context.CancelFunc
	state  dto.BackgroundResponseState
}
type backgroundResponsesWork func(context.Context) (provider.UpstreamCallResponse, llm.Response, error)

func (r *Runtime) startBackgroundResponses(model string, plan responseStatePlan, work backgroundResponsesWork) (provider.UpstreamCallResponse, error) {
	if plan.state == nil || !plan.state.Background {
		return provider.UpstreamCallResponse{}, fmt.Errorf("background response requires background state")
	}
	if !plan.state.Store {
		return provider.UpstreamCallResponse{}, fmt.Errorf("background response requires store=true")
	}

	if r.backgroundSem != nil {
		select {
		case r.backgroundSem <- struct{}{}:
		default:
			return provider.UpstreamCallResponse{}, fmt.Errorf("background response capacity reached (%d active jobs)", cap(r.backgroundSem))
		}
	}
	releaseSem := true
	defer func() {
		if releaseSem && r.backgroundSem != nil {
			<-r.backgroundSem
		}
	}()

	id, err := newGatewayResponseID()
	if err != nil {
		return provider.UpstreamCallResponse{}, err
	}
	state := dto.BackgroundResponseState{
		ID:                 id,
		Model:              model,
		Status:             "queued",
		PreviousResponseID: plan.state.PreviousResponseID,
		ConversationID:     plan.state.ConversationID,
		Store:              true,
		CreatedAt:          time.Now().Unix(),
	}
	payload, err := EncodeBackgroundResponseState(state)
	if err != nil {
		return provider.UpstreamCallResponse{}, err
	}
	saveCtx, saveCancel := context.WithTimeout(context.Background(), backgroundStatusWriteTimeout)
	err = r.responseState.SaveResponse(saveCtx, id, responsestate.Record{
		Messages:    responsestate.CloneMessages(plan.history),
		Continuable: false,
		Payload:     payload,
		Status:      state.Status,
		ExpiresAt:   time.Now().Add(responsestate.BackgroundRetention),
	})
	saveCancel()
	if err != nil {
		return provider.UpstreamCallResponse{}, err
	}

	parent := r.shutdownCtx
	if parent == nil {
		parent = context.Background()
	}
	bgctx, cancel := context.WithTimeout(parent, responsestate.BackgroundRetention)
	r.backgroundMu.Lock()
	if r.background == nil {
		r.background = make(map[string]backgroundJob)
	}
	r.background[id] = backgroundJob{cancel: cancel, state: state}
	r.backgroundMu.Unlock()

	releaseSem = false
	r.backgroundWg.Add(1)
	go r.runBackgroundResponses(bgctx, id, plan, work)

	return provider.UpstreamCallResponse{
		StatusCode: http.StatusOK,
		Header:     map[string][]string{"Content-Type": {"application/json"}},
		Body:       payload,
	}, nil
}
func (r *Runtime) runBackgroundResponses(ctx context.Context, id string, plan responseStatePlan, work backgroundResponsesWork) {
	defer r.backgroundWg.Done()
	defer func() {
		if r.backgroundSem != nil {
			<-r.backgroundSem
		}
	}()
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
		r.setBackgroundStatus(id, "failed", ErrorMessage(upstreamResponse.Body, upstreamResponse.StatusCode))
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
	persistCtx, persistCancel := context.WithTimeout(context.Background(), backgroundStatusWriteTimeout)
	defer persistCancel()
	if err := r.persistResponsesState(persistCtx, plan, response); err != nil {
		payload, encodeErr := EncodeBackgroundResponseState(dto.BackgroundResponseState{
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
			record, loadErr := r.responseState.LoadResponse(persistCtx, id)
			if loadErr == nil && record.Status != "cancelled" {
				record.Payload = payload
				record.Status = "failed"
				record.Continuable = false
				if err := r.responseState.SaveResponse(persistCtx, id, record); err != nil {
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
	payload, err := EncodeBackgroundResponseState(job.state)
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
	payload, err := EncodeBackgroundResponseState(job.state)
	if err != nil {
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), backgroundStatusWriteTimeout)
	defer cancel()
	record, err := r.responseState.LoadResponse(ctx, id)
	if err != nil || record.Status == "cancelled" {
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
