package hardcover

import (
	"context"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/drallgood/audiobookshelf-hardcover-sync/internal/util"
)

const (
	throttleTestRate    = 20 * time.Millisecond
	throttleTestBackoff = 4 * throttleTestRate
)

// newThrottledServer answers the first `throttled` requests the way Hardcover
// throttles (429, {"error":"Throttled"}, no Retry-After or rate-limit headers)
// and every later request with a successful GraphQL response carrying
// successHeaders.
func newThrottledServer(t *testing.T, throttled int32, successHeaders map[string]string) (*Client, *atomic.Int32) {
	t.Helper()
	var requests atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if requests.Add(1) <= throttled {
			w.WriteHeader(http.StatusTooManyRequests)
			_, _ = w.Write([]byte(`{"error":"Throttled"}`))
			return
		}
		for name, value := range successHeaders {
			w.Header().Set(name, value)
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"data":{"books":[{"id":1}]}}`))
	}))
	t.Cleanup(server.Close)

	client := CreateTestClient(server)
	client.maxRetries = 3
	client.retryDelay = time.Millisecond
	client.rateLimiter = util.NewRateLimiter(throttleTestRate, 1, client.logger)
	client.rateLimiter.SetBackoffFactor(float64(throttleTestBackoff / throttleTestRate))
	client.rateLimiter.SetJitterFactor(0)
	return client, &requests
}

func queryBooks(client *Client) error {
	var response struct {
		Books []struct {
			ID int `json:"id"`
		} `json:"books"`
	}
	return client.GraphQLQuery(context.Background(), `query ThrottleTest { books { id } }`, nil, &response)
}

func TestGraphQLQuery_BareThrottleBacksOffTheRetryOnly(t *testing.T) {
	client, requests := newThrottledServer(t, 1, nil)

	start := time.Now()
	require.NoError(t, queryBooks(client))

	assert.Equal(t, int32(2), requests.Load())
	assert.GreaterOrEqual(t, time.Since(start), throttleTestBackoff,
		"the retry must wait out the limiter's backoff")
	assert.Equal(t, throttleTestRate, client.rateLimiter.GetRate(),
		"requests after the throttled one must run at the configured rate")
}

func TestGraphQLQuery_BareThrottleKeepsBackingOffUntilARequestSucceeds(t *testing.T) {
	client, requests := newThrottledServer(t, 2, nil)
	client.maxRetries = 1

	require.Error(t, queryBooks(client), "two throttles exhaust the single retry")
	assert.Equal(t, int32(2), requests.Load())
	assert.Greater(t, client.rateLimiter.GetRate(), throttleTestRate,
		"pacing stays escalated while Hardcover is still throttling")

	require.NoError(t, queryBooks(client))
	assert.Equal(t, throttleTestRate, client.rateLimiter.GetRate())
}

func TestGraphQLQuery_QuotaHeadersOnSuccessKeepLimiterPacing(t *testing.T) {
	// One request per second is the pace the limiter derives from this policy;
	// it is slower than the configured rate and must not be overridden.
	client, _ := newThrottledServer(t, 1, map[string]string{
		"RateLimit":        `"Free";r=50;t=42`,
		"RateLimit-Policy": `"Free";q=60;w=60`,
	})

	require.NoError(t, queryBooks(client))

	assert.Equal(t, time.Second, client.rateLimiter.GetRate())
}

// Clients of one profile share a limiter, so the request that ends a throttle
// can come from another client than the one that was throttled.
func TestGraphQLQuery_BareThrottleEndsForAllClientsSharingALimiter(t *testing.T) {
	throttled, _ := newThrottledServer(t, 1, nil)
	throttled.maxRetries = 0
	other, _ := newThrottledServer(t, 0, nil)
	other.rateLimiter = throttled.rateLimiter

	require.Error(t, queryBooks(throttled))
	require.Greater(t, throttled.rateLimiter.GetRate(), throttleTestRate)

	require.NoError(t, queryBooks(other))
	assert.Equal(t, throttleTestRate, throttled.rateLimiter.GetRate())
}
