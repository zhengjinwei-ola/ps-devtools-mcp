package testdeploy

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"time"
)

const (
	flowTimeout     = 10 * time.Second
	maxFlowResponse = 16 << 10
)

type flowClient struct{ http *http.Client }

func newFlowClient(transport http.RoundTripper) flowClient {
	if transport == nil {
		t := http.DefaultTransport.(*http.Transport).Clone()
		t.Proxy = nil
		transport = t
	}
	return flowClient{http: &http.Client{Transport: transport, Timeout: flowTimeout, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}}
}

func (c flowClient) trigger(ctx context.Context, endpoint string, payload map[string]string) (DeploymentStatus, string) {
	const unknown = "Flow trigger result unknown; check the target pipeline's run history before retrying"
	body, _ := json.Marshal(payload)
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, bytes.NewReader(body))
	if err != nil {
		return FlowUnknown, unknown
	}
	req.Header.Set("Content-Type", "application/json")
	// No replayable body, redirects, or application retries for a non-idempotent trigger.
	req.GetBody = nil
	resp, err := c.http.Do(req)
	if err != nil {
		return FlowUnknown, unknown
	}
	defer resp.Body.Close()
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return FlowUnknown, fmt.Sprintf("%s (HTTP %d)", unknown, resp.StatusCode)
	}
	raw, err := io.ReadAll(io.LimitReader(resp.Body, maxFlowResponse+1))
	if err != nil || len(raw) > maxFlowResponse {
		return FlowUnknown, unknown
	}
	var reply struct {
		Successful *bool `json:"successful"`
	}
	if json.Unmarshal(raw, &reply) != nil || reply.Successful == nil {
		return FlowUnknown, unknown
	}
	if !*reply.Successful {
		return FlowRejected, "Flow rejected the trigger (successful=false); check the target pipeline's webhook settings"
	}
	return FlowTriggered, "Flow accepted the trigger; deployment is not verified. Check the target pipeline's run history"
}
