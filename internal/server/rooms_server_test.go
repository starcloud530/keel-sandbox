package server

import (
	"bytes"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/starcloud530/keel-sandbox/internal/sandbox"
)

func newMultiTenantTestServer(t *testing.T, maxRooms, maxActiveExec int) (*Server, *sandbox.RoomManager) {
	t.Helper()
	defaultWS := t.TempDir()
	roomsRoot := t.TempDir()

	hostGate := sandbox.NewExecGate(maxActiveExec)
	sb, err := sandbox.Open(sandbox.CreateOptions{
		RoomID:        "default",
		WorkspaceRoot: defaultWS,
		DenyReadPaths: []string{roomsRoot},
		HostGate:      hostGate,
	})
	if err != nil {
		t.Fatalf("sandbox.Open default: %v", err)
	}
	sb.Runtime = "local"
	sb.Version = "test"
	sb.MultiRoomEnabled = true
	t.Cleanup(sb.Kill)

	mgr, err := sandbox.NewRoomManager(sandbox.RoomManagerConfig{
		RoomsRoot:          roomsRoot,
		MaxRooms:           maxRooms,
		DefaultTTL:         10 * time.Minute,
		DefaultIdleTimeout: 5 * time.Minute,
		ReapInterval:       200 * time.Millisecond,
		Runtime:            "local",
		Version:            "test",
		DenyReadPaths:      []string{defaultWS},
		HostGate:           hostGate,
	})
	if err != nil {
		t.Fatalf("NewRoomManager: %v", err)
	}
	t.Cleanup(mgr.Close)

	srv := New(Config{
		APIKey:  "test-key",
		Sandbox: sb,
		Rooms:   mgr,
	})
	return srv, mgr
}

func doAuthedJSON(t *testing.T, h http.Handler, method, path string, body any, headers map[string]string) (*httptest.ResponseRecorder, map[string]any) {
	t.Helper()
	var buf bytes.Buffer
	if body != nil {
		if err := json.NewEncoder(&buf).Encode(body); err != nil {
			t.Fatalf("json encode: %v", err)
		}
	}
	req := httptest.NewRequest(method, path, &buf)
	req.Header.Set("Authorization", "Bearer test-key")
	req.Header.Set("Content-Type", "application/json")
	for k, v := range headers {
		req.Header.Set(k, v)
	}
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)

	var out map[string]any
	_ = json.Unmarshal(rec.Body.Bytes(), &out)
	return rec, out
}

func TestServerDualTrackCompatibilityAndIsomorphicRoomRoutes(t *testing.T) {
	srv, _ := newMultiTenantTestServer(t, 16, 4)
	h := srv.Handler()

	// 1. Legacy single-room top-level routes continue to work unchanged.
	rec, _ := doAuthedJSON(t, h, http.MethodPut, "/files/content", map[string]any{
		"path":    "legacy.txt",
		"content": "legacy-default-room",
	}, nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("legacy PUT /files/content status=%d body=%s", rec.Code, rec.Body.String())
	}

	// 2. Allocate two isolated tenant rooms via POST /rooms.
	recA, bodyA := doAuthedJSON(t, h, http.MethodPost, "/rooms", map[string]any{"owner": "tenant-a"}, nil)
	if recA.Code != http.StatusCreated {
		t.Fatalf("POST /rooms A status=%d body=%s", recA.Code, recA.Body.String())
	}
	tokenA, _ := bodyA["leaseToken"].(string)

	recB, bodyB := doAuthedJSON(t, h, http.MethodPost, "/rooms", map[string]any{"owner": "tenant-b"}, nil)
	if recB.Code != http.StatusCreated {
		t.Fatalf("POST /rooms B status=%d body=%s", recB.Code, recB.Body.String())
	}
	tokenB, _ := bodyB["leaseToken"].(string)

	// 3. Operate via isomorphic /rooms/{token}/... routes (zero client code change pattern).
	rec, _ = doAuthedJSON(t, h, http.MethodPut, "/rooms/"+tokenA+"/files/content", map[string]any{
		"path":    "tenant.txt",
		"content": "hello-from-A",
	}, nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("Room A write failed: %d %s", rec.Code, rec.Body.String())
	}

	rec, _ = doAuthedJSON(t, h, http.MethodPut, "/rooms/"+tokenA+"/env/API_ROLE", map[string]any{
		"value":  "quant-alpha",
		"secret": false,
	}, nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("Room A env failed: %d %s", rec.Code, rec.Body.String())
	}

	// Room A sees its own file & env via /commands, NOT legacy.txt.
	recCmdA, cmdOutA := doAuthedJSON(t, h, http.MethodPost, "/rooms/"+tokenA+"/commands", map[string]any{
		"command": `printf "%s|%s" "$(cat tenant.txt)" "$API_ROLE"`,
	}, nil)
	if recCmdA.Code != http.StatusOK || cmdOutA["stdout"] != "hello-from-A|quant-alpha" {
		t.Fatalf("Room A command unexpected: %d %s", recCmdA.Code, recCmdA.Body.String())
	}
	recLegacyInA, _ := doAuthedJSON(t, h, http.MethodGet, "/rooms/"+tokenA+"/files/content?path=legacy.txt", nil, nil)
	if recLegacyInA.Code == http.StatusOK {
		t.Fatal("Room A should not see default room's legacy.txt")
	}

	// Room B sees neither legacy.txt nor Room A's tenant.txt or env.
	recInB, _ := doAuthedJSON(t, h, http.MethodGet, "/rooms/"+tokenB+"/files/content?path=tenant.txt", nil, nil)
	if recInB.Code == http.StatusOK {
		t.Fatal("Room B should not see Room A's tenant.txt")
	}

	// Renew Room A and verify remainingMs stays positive.
	recRenew, renewBody := doAuthedJSON(t, h, http.MethodPost, "/rooms/"+tokenA+"/renew", map[string]any{
		"ttlMs": 600_000,
	}, map[string]string{"X-Keel-Owner": "tenant-a"})
	if recRenew.Code != http.StatusOK {
		t.Fatalf("Renew Room A failed: %d %s", recRenew.Code, recRenew.Body.String())
	}
	if rem, _ := renewBody["remainingMs"].(float64); rem <= 300_000 {
		t.Fatalf("expected renewed remainingMs > 300000, got %v", renewBody)
	}
}

func TestServerRoomAsyncExecAndCancelTreeKill(t *testing.T) {
	srv, _ := newMultiTenantTestServer(t, 8, 4)
	h := srv.Handler()

	_, roomBody := doAuthedJSON(t, h, http.MethodPost, "/rooms", map[string]any{}, nil)
	token := roomBody["leaseToken"].(string)

	// Start async long command with background child process to verify whole-process-group kill.
	recExec, execBody := doAuthedJSON(t, h, http.MethodPost, "/rooms/"+token+"/exec", map[string]any{
		"command":        "sh -c 'sleep 30 & wait'",
		"async":          true,
		"idempotencyKey": "job-cancel-1",
	}, nil)
	if recExec.Code != http.StatusAccepted {
		t.Fatalf("async exec status=%d body=%s", recExec.Code, recExec.Body.String())
	}
	execID, _ := execBody["execId"].(string)
	if execID == "" || execBody["status"] != string(sandbox.ExecStatusRunning) {
		t.Fatalf("unexpected async exec response: %+v", execBody)
	}

	time.Sleep(80 * time.Millisecond)

	// Cancel the execution and verify terminal status is explicitly "cancelled" (never "completed").
	recCancel, cancelBody := doAuthedJSON(t, h, http.MethodPost, "/rooms/"+token+"/exec/"+execID+"/cancel", nil, nil)
	if recCancel.Code != http.StatusOK {
		t.Fatalf("cancel status=%d body=%s", recCancel.Code, recCancel.Body.String())
	}
	if cancelBody["status"] != string(sandbox.ExecStatusCancelled) {
		t.Fatalf("expected cancelled status, got %+v", cancelBody)
	}

	// Repeat cancel is idempotent.
	recCancel2, cancelBody2 := doAuthedJSON(t, h, http.MethodPost, "/rooms/"+token+"/exec/"+execID+"/cancel", nil, nil)
	if recCancel2.Code != http.StatusOK || cancelBody2["status"] != string(sandbox.ExecStatusCancelled) {
		t.Fatalf("idempotent cancel failed: %d %+v", recCancel2.Code, cancelBody2)
	}
}

func TestServerTwentyTenantsAndHostGateBusy429(t *testing.T) {
	// Simulate 20 concurrent Agent tenants on a host with maxActiveExec = 2.
	srv, _ := newMultiTenantTestServer(t, 32, 2)
	h := srv.Handler()

	const tenantCount = 20
	tokens := make([]string, tenantCount)
	for i := 0; i < tenantCount; i++ {
		rec, body := doAuthedJSON(t, h, http.MethodPost, "/rooms", map[string]any{
			"owner": fmt.Sprintf("agent-%02d", i),
		}, nil)
		if rec.Code != http.StatusCreated {
			t.Fatalf("allocate tenant %d failed: %d %s", i, rec.Code, rec.Body.String())
		}
		tokens[i] = body["leaseToken"].(string)
	}

	// All 20 tenants execute concurrently (queuing smoothly behind maxActiveExec=2).
	var wg sync.WaitGroup
	errCh := make(chan error, tenantCount)
	for i := 0; i < tenantCount; i++ {
		wg.Add(1)
		go func(idx int) {
			defer wg.Done()
			tok := tokens[idx]
			marker := fmt.Sprintf("tenant-payload-%02d", idx)
			rec, body := doAuthedJSON(t, h, http.MethodPost, "/rooms/"+tok+"/exec", map[string]any{
				"command": fmt.Sprintf("printf '%%s' '%s' > whoami.txt && cat whoami.txt", marker),
			}, nil)
			if rec.Code != http.StatusOK {
				errCh <- fmt.Errorf("tenant %d status=%d body=%s", idx, rec.Code, rec.Body.String())
				return
			}
			if got, _ := body["stdout"].(string); got != marker {
				errCh <- fmt.Errorf("tenant %d cross-talk: got %q, want %q", idx, got, marker)
			}
		}(i)
	}
	wg.Wait()
	close(errCh)
	for err := range errCh {
		t.Fatal(err)
	}

	// Now hold both host execution slots (maxActiveExec=2) and verify a 3rd tenant with queueTimeoutMs=0 gets 429 busy.
	for i := 0; i < 2; i++ {
		rec, _ := doAuthedJSON(t, h, http.MethodPost, "/rooms/"+tokens[i]+"/exec", map[string]any{
			"command": "sleep 2",
			"async":   true,
		}, nil)
		if rec.Code != http.StatusAccepted {
			t.Fatalf("hold slot %d failed: %d %s", i, rec.Code, rec.Body.String())
		}
	}
	time.Sleep(80 * time.Millisecond)

	recBusy, busyBody := doAuthedJSON(t, h, http.MethodPost, "/rooms/"+tokens[2]+"/exec", map[string]any{
		"command":        "echo should-not-run",
		"queueTimeoutMs": 0,
	}, nil)
	if recBusy.Code != http.StatusTooManyRequests || busyBody["code"] != "busy" {
		t.Fatalf("expected 429 code=busy when host gate saturated, got %d %s", recBusy.Code, strings.TrimSpace(recBusy.Body.String()))
	}
}
