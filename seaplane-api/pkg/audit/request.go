package audit

import "context"

// Decision describes the application's authorization decision independently of the response.
type Decision string

const (
	Unknown Decision = "unknown"
	Allow   Decision = "allow"
	Deny    Decision = "deny"
	Error   Decision = "error"
)

type requestKey struct{}

// Request holds audit facts produced by the router, admission and handlers.
type Request struct {
	Operation         string
	RequestedResource string
	ResourceID        string
	Decision          Decision
}

func Begin(ctx context.Context) (context.Context, *Request) {
	request := &Request{Decision: Unknown}
	return context.WithValue(ctx, requestKey{}, request), request
}

func FromContext(ctx context.Context) *Request {
	request, _ := ctx.Value(requestKey{}).(*Request)
	return request
}

func RecordDecision(ctx context.Context, decision Decision) {
	if request := FromContext(ctx); request != nil {
		request.Decision = decision
	}
}

func RecordResource(ctx context.Context, id string) {
	if request := FromContext(ctx); request != nil && id != "" {
		request.ResourceID = id
	}
}

func RecordRequestedResource(ctx context.Context, name string) {
	if request := FromContext(ctx); request != nil && request.RequestedResource == "" {
		request.RequestedResource = name
	}
}
