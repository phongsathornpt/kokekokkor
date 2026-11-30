package bootstrap

import (
	"context"
	"testing"

	"github.com/phongsathornpt/kokekokkor/internal/domain/responsestate"
)

// A database-less deployment gets a nil *repository.Store from resolveCatalog.
// Wrapping it without unwrapping the pointer would store a non-nil interface
// around a nil pointer, defeating the in-memory fallback and dereferencing nil
// on the first stored-response call.
func TestResponseStateServiceFallsBackWhenStoreIsNil(t *testing.T) {
	service := responseStateService(nil)
	if err := service.SaveResponse(context.Background(), "resp_1", responsestate.Record{Status: "completed"}); err != nil {
		t.Fatalf("save response through fallback: %v", err)
	}
	record, err := service.LoadResponse(context.Background(), "resp_1")
	if err != nil {
		t.Fatalf("load response through fallback: %v", err)
	}
	if record.Status != "completed" {
		t.Fatalf("status = %q, want completed", record.Status)
	}
}
