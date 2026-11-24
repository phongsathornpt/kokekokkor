package provider

import "testing"

func TestRetryableStatus(t *testing.T) {
	retryable := []int{429, 500, 502, 503, 504, 529}
	for _, status := range retryable {
		if !RetryableStatus(status) {
			t.Errorf("RetryableStatus(%d) = false, want true", status)
		}
	}
	notRetryable := []int{0, 200, 201, 204, 301, 400, 401, 403, 404, 409, 422, 501, 505, 600}
	for _, status := range notRetryable {
		if RetryableStatus(status) {
			t.Errorf("RetryableStatus(%d) = true, want false", status)
		}
	}
}
