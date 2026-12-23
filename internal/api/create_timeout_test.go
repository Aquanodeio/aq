package api

import (
	"io"
	"net/http"
	"strings"
	"testing"
	"time"
)

type roundTrip func(*http.Request) (*http.Response, error)

func (f roundTrip) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

// The client's timeout reaches the transport as the request's deadline.
func TestRequestsThatRentGetSixtySeconds(t *testing.T) {
	left := map[string]time.Duration{}
	c := NewAuthed("http://example.test", "k", "t")
	c.HTTP.Transport = roundTrip(func(r *http.Request) (*http.Response, error) {
		deadline, ok := r.Context().Deadline()
		if !ok {
			t.Errorf("%s has no deadline", r.URL.Path)
		}
		left[r.URL.Path] = time.Until(deadline)
		return &http.Response{StatusCode: 200, Header: http.Header{}, Body: io.NopCloser(strings.NewReader(`{"success":true,"data":{"deploymentId":1}}`))}, nil
	})
	_, _ = c.Up(UpRequest{})
	_, _ = c.Deploy(DeployRequest{})
	_, _ = c.CreateSetup(CreateSetupRequest{})
	_, _ = c.StartSetup("p", StartSetupRequest{})
	_, _ = c.MoveSetup("p", MoveSetupRequest{})
	if len(left) != 5 {
		t.Fatalf("calls seen: %v", left)
	}
	for path, d := range left {
		if d < 55*time.Second || d > 60*time.Second {
			t.Errorf("%s had %s, want 60s", path, d)
		}
	}
	_, _ = c.DeploymentStatus(1)
	if d := left["/deployments/1/status"]; d > 30*time.Second {
		t.Errorf("a read keeps the ordinary timeout, got %s", d)
	}
}
