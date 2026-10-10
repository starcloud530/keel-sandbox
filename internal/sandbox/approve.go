package sandbox

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"time"
)

// ApprovalType mirrors Keel ApprovalRequest.type.
type ApprovalType string

const (
	ApprovalWrite ApprovalType = "write"
	ApprovalEdit  ApprovalType = "edit"
	ApprovalRun   ApprovalType = "run"
	ApprovalStart ApprovalType = "start"
)

// ApprovalRequest is sent to an Approver before mutating ops / commands.
type ApprovalRequest struct {
	Type    ApprovalType `json:"type"`
	Path    string       `json:"path,omitempty"`
	OldText string       `json:"oldText,omitempty"`
	NewText string       `json:"newText,omitempty"`
	Command string       `json:"command,omitempty"`
}

// Approver decides whether an action may proceed. Nil Approver = auto-approve
// (HTTP-server default; there is no interactive TTY in process).
type Approver func(ctx context.Context, req ApprovalRequest) error

// ApprovalDenied is returned when an Approver rejects a request.
type ApprovalDenied struct {
	Request ApprovalRequest
}

func (e *ApprovalDenied) Error() string {
	return fmt.Sprintf("审批拒绝了这次 %s", e.Request.Type)
}

// AssertApproved invokes approve when set; nil approve is a no-op (auto-approve).
func AssertApproved(ctx context.Context, approve Approver, req ApprovalRequest) error {
	if approve == nil {
		return nil
	}
	return approve(ctx, req)
}

// DenyAllApprover rejects every request (used when --auto-approve=false and no webhook).
func DenyAllApprover(_ context.Context, req ApprovalRequest) error {
	return &ApprovalDenied{Request: req}
}

// WebhookApprover POSTs the request JSON to url and expects {"allow":true} (or HTTP 200 with allow omitted treated as deny).
func WebhookApprover(url string, timeout time.Duration, client *http.Client) Approver {
	if timeout <= 0 {
		timeout = 30 * time.Second
	}
	if client == nil {
		client = &http.Client{Timeout: timeout}
	}
	return func(ctx context.Context, req ApprovalRequest) error {
		body, err := json.Marshal(req)
		if err != nil {
			return err
		}
		httpReq, err := http.NewRequestWithContext(ctx, http.MethodPost, url, bytes.NewReader(body))
		if err != nil {
			return err
		}
		httpReq.Header.Set("Content-Type", "application/json; charset=utf-8")
		resp, err := client.Do(httpReq)
		if err != nil {
			return fmt.Errorf("审批回调失败: %w", err)
		}
		defer resp.Body.Close()
		if resp.StatusCode < 200 || resp.StatusCode >= 300 {
			return &ApprovalDenied{Request: req}
		}
		var out struct {
			Allow *bool `json:"allow"`
		}
		_ = json.NewDecoder(resp.Body).Decode(&out)
		if out.Allow == nil || !*out.Allow {
			return &ApprovalDenied{Request: req}
		}
		return nil
	}
}
