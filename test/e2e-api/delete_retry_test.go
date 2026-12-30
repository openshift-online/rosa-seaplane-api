package e2e_test

import (
	"context"
	"net/http"
	"time"

	. "github.com/onsi/gomega"
)

// deleteWithConflictRetry issues a DELETE and retries on 409. Deletes can
// race the operator's finalizer/status writes: the API answers 409
// (RESOURCE-CONFLICT-001) when the object changed since the server read it,
// and callers are expected to reload and retry. The DELETE requests and the
// backoff between attempts are both tied to ctx; when ctx is canceled the
// request fails or the retry loop returns the last response immediately.
func deleteWithConflictRetry(ctx context.Context, client *APIClient, path, accountID string) *APIResponse {
	for attempt := 1; ; attempt++ {
		response, err := client.DeleteContext(ctx, path, accountID)
		Expect(err).NotTo(HaveOccurred())
		if response.StatusCode != http.StatusConflict || attempt == 5 {
			return response
		}
		timer := time.NewTimer(time.Duration(attempt) * time.Second)
		select {
		case <-ctx.Done():
			timer.Stop()
			return response
		case <-timer.C:
		}
	}
}
