package server

import (
	"net/http"
	"strings"
	"testing"
)

func TestCredentialsCRUDAndRedactionHTTP(t *testing.T) {
	srv, _ := newMultiTenantTestServer(t, 8, 4)
	h := srv.Handler()

	// Allocate a tenant room and verify /rooms/{token}/credentials lifecycle.
	recRoom, roomBody := doAuthedJSON(t, h, http.MethodPost, "/rooms", map[string]any{"owner": "quant-user"}, nil)
	if recRoom.Code != http.StatusCreated {
		t.Fatalf("allocate room: %d %s", recRoom.Code, recRoom.Body.String())
	}
	token := roomBody["leaseToken"].(string)

	// Reject insecure http:// targetUrl by default.
	recInsec, _ := doAuthedJSON(t, h, http.MethodPut, "/rooms/"+token+"/credentials/tushare", map[string]any{
		"targetUrl":   "http://api.tushare.pro",
		"headerValue": "Bearer ts-secret-123",
	}, nil)
	if recInsec.Code != http.StatusBadRequest {
		t.Fatalf("expected 400 for plain http targetUrl without allowInsecureHttp, got %d", recInsec.Code)
	}

	// Reject forbidden hop/control header names.
	recBadHdr, _ := doAuthedJSON(t, h, http.MethodPut, "/rooms/"+token+"/credentials/tushare", map[string]any{
		"targetUrl":   "https://api.tushare.pro",
		"headerName":  "Host",
		"headerValue": "evil.com",
	}, nil)
	if recBadHdr.Code != http.StatusBadRequest {
		t.Fatalf("expected 400 for Host header override, got %d", recBadHdr.Code)
	}

	// Put valid HTTPS credential and ensure response NEVER echoes headerValue.
	const rawSecret = "Bearer ghp_TOP_SECRET_DO_NOT_ECHO"
	recPut, putBody := doAuthedJSON(t, h, http.MethodPut, "/rooms/"+token+"/credentials/github-api", map[string]any{
		"targetUrl":   "https://api.github.com",
		"headerName":  "Authorization",
		"headerValue": rawSecret,
	}, nil)
	if recPut.Code != http.StatusOK {
		t.Fatalf("PUT credential failed: %d %s", recPut.Code, recPut.Body.String())
	}
	if strings.Contains(recPut.Body.String(), "ghp_TOP_SECRET") {
		t.Fatalf("SECURITY FAILURE: PUT /credentials echoed secret value: %s", recPut.Body.String())
	}
	if putBody["envVar"] != "KEEL_EGRESS_GITHUB_API_URL" {
		t.Fatalf("unexpected envVar: %+v", putBody)
	}

	// List credentials -> redacted metadata only.
	recList, listBody := doAuthedJSON(t, h, http.MethodGet, "/rooms/"+token+"/credentials", nil, nil)
	if recList.Code != http.StatusOK || strings.Contains(recList.Body.String(), "ghp_TOP_SECRET") {
		t.Fatalf("GET /credentials failed or leaked secret: %d %s", recList.Code, recList.Body.String())
	}
	creds, _ := listBody["credentials"].([]any)
	if len(creds) != 1 {
		t.Fatalf("expected 1 credential rule, got %+v", listBody)
	}

	// GET /info reflects capabilities.credentialBroker == true and credentialCount == 1.
	recInfo, infoBody := doAuthedJSON(t, h, http.MethodGet, "/rooms/"+token+"/info", nil, nil)
	if recInfo.Code != http.StatusOK {
		t.Fatalf("GET /info failed: %d", recInfo.Code)
	}
	caps, _ := infoBody["capabilities"].(map[string]any)
	if caps["credentialBroker"] != true || infoBody["credentialCount"] != float64(1) {
		t.Fatalf("unexpected /info credential capabilities: %+v", infoBody)
	}

	// Delete credential and verify 404 on repeat delete.
	recDel, _ := doAuthedJSON(t, h, http.MethodDelete, "/rooms/"+token+"/credentials/github-api", nil, nil)
	if recDel.Code != http.StatusOK {
		t.Fatalf("DELETE credential failed: %d %s", recDel.Code, recDel.Body.String())
	}
	recDel2, _ := doAuthedJSON(t, h, http.MethodDelete, "/rooms/"+token+"/credentials/github-api", nil, nil)
	if recDel2.Code != http.StatusNotFound {
		t.Fatalf("expected 404 on missing credential delete, got %d", recDel2.Code)
	}
}
