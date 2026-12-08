package ratelimit

import (
	"context"
	"fmt"
	"log/slog"
	"math"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/prometheus/client_golang/prometheus"
	"github.com/prometheus/client_golang/prometheus/promauto"

	"github.com/openshift-online/rosa-seaplane-api/seaplane-api/pkg/api"
	"github.com/openshift-online/rosa-seaplane-api/seaplane-api/pkg/middleware"
)

var requestsTotal = promauto.NewCounterVec(
	prometheus.CounterOpts{
		Name: "ratelimit_requests_total",
		Help: "Rate limited request results",
	},
	[]string{"method", "path", "result"},
)

var middlewareEnabled = promauto.NewGauge(prometheus.GaugeOpts{
	Name: "ratelimit_middleware_enabled",
	Help: "Whether the API rate limiter is enabled in this process.",
})

const (
	outcomeOK              = "ok"
	outcomeOverLimit       = "over_limit"
	outcomeFailureMode     = "failure_mode_allowed"
	outcomeDisabled        = "disabled"
	outcomeMissingIdentity = "missing_identity"
	outcomeExempt          = "exempt"
)

var decisionsTotal = promauto.NewCounterVec(prometheus.CounterOpts{
	Name: "ratelimit_decisions_total",
	Help: "API requests by limiter outcome, including requests that bypass rate limiting.",
}, []string{"outcome"})

func init() {
	// Export each outcome even when this process has received no requests yet.
	for _, outcome := range []string{outcomeOK, outcomeOverLimit, outcomeFailureMode,
		outcomeDisabled, outcomeMissingIdentity, outcomeExempt} {
		decisionsTotal.WithLabelValues(outcome)
	}
}

type Limiter struct {
	limiter RateLimiter
	config  *Config
	logger  *slog.Logger
}

func New(rl RateLimiter, cfg *Config, logger *slog.Logger) *Limiter {
	enabled := 0.0
	if cfg.Enabled {
		enabled = 1
	}
	middlewareEnabled.Set(enabled)
	return &Limiter{
		limiter: rl,
		config:  cfg,
		logger:  logger,
	}
}

func (l *Limiter) Middleware(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !l.config.Enabled {
			decisionsTotal.WithLabelValues(outcomeDisabled).Inc()
			next.ServeHTTP(w, r)
			return
		}

		callerID := middleware.GetAccountID(r.Context())
		if callerID == "" {
			decisionsTotal.WithLabelValues(outcomeMissingIdentity).Inc()
			next.ServeHTTP(w, r)
			return
		}

		if l.config.isExempt(callerID) {
			decisionsTotal.WithLabelValues(outcomeExempt).Inc()
			next.ServeHTTP(w, r)
			return
		}

		limit := l.findLimit(r.Method, r.URL.Path)
		key := fmt.Sprintf("rl:%s:%s:%s", callerID, r.Method, limit.Path)

		rctx, cancel := context.WithTimeout(r.Context(), time.Duration(l.config.RedisTimeout)*time.Millisecond)
		res, err := l.limiter.Allow(rctx, key, Limit{
			Rate:   limit.Rate,
			Burst:  limit.Burst,
			Period: time.Duration(limit.Window) * time.Second,
		})
		cancel()

		if err != nil {
			requestsTotal.WithLabelValues(r.Method, limit.Path, outcomeFailureMode).Inc()
			decisionsTotal.WithLabelValues(outcomeFailureMode).Inc()
			l.logger.Warn("rate limit check failed, allowing request",
				"error_type", fmt.Sprintf("%T", err),
				"method", r.Method,
				"path", limit.Path,
			)
			next.ServeHTTP(w, r)
			return
		}

		w.Header().Set("X-RateLimit-Limit", strconv.Itoa(limit.Rate))
		w.Header().Set("X-RateLimit-Remaining", strconv.Itoa(res.Remaining))
		w.Header().Set("X-RateLimit-Reset", strconv.Itoa(int(math.Ceil(res.ResetAfter.Seconds()))))

		if res.Allowed == 0 {
			requestsTotal.WithLabelValues(r.Method, limit.Path, outcomeOverLimit).Inc()
			decisionsTotal.WithLabelValues(outcomeOverLimit).Inc()
			retryAfter := max(int(math.Ceil(res.RetryAfter.Seconds())), 1)
			l.logger.Warn("rate limit exceeded",
				"account_id", callerID,
				"method", r.Method,
				"path", limit.Path,
				"rate", limit.Rate,
				"retry_after", retryAfter,
			)
			w.Header().Set("Retry-After", strconv.Itoa(retryAfter))
			l.writeRateLimitError(w, r.Method, limit.Path, limit, retryAfter)
			return
		}

		requestsTotal.WithLabelValues(r.Method, limit.Path, outcomeOK).Inc()
		decisionsTotal.WithLabelValues(outcomeOK).Inc()
		next.ServeHTTP(w, r)
	})
}

func (l *Limiter) findLimit(method, path string) RouteLimit {
	for _, r := range l.config.Routes {
		if !strings.EqualFold(r.Method, method) {
			continue
		}
		if matchPath(r.Path, path) {
			return r
		}
	}
	return RouteLimit{
		Path:   "default",
		Rate:   l.config.Default.Rate,
		Burst:  l.config.Default.Burst,
		Window: l.config.Default.Window,
	}
}

var errRateLimit = api.APIError{
	Code:       "RATE-LIMIT-001",
	HTTPStatus: http.StatusTooManyRequests,
	Message:    "Too Many Requests",
	Reason:     "429 Too Many Requests — %s %s, %d req/%ds, retry after %ds",
}

func (l *Limiter) writeRateLimitError(w http.ResponseWriter, method, path string, limit RouteLimit, retryAfter int) {
	if err := api.WriteError(w, errRateLimit.WithReason(method, path, limit.Rate, limit.Window, retryAfter)); err != nil {
		l.logger.Error("failed to write rate limit error response", "error", err)
	}
}
