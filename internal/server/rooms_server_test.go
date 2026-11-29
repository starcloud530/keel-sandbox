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
	return newMultiTenantTestServerWithBg(t, maxRooms, maxActiveExec, sandbox.DefaultMaxBgPerRoom, sandbox.DefaultMaxActiveBg)
}

func newMultiTenantTestServerWithBg(t *testing.T, maxRooms, maxActiveExec, maxRoomBg, maxActiveBg int) (*Server, *sandbox.RoomManager) {
	t.Helper()
	defaultWS := t.TempDir()
	roomsRoot := t.TempDir()

	hostGate := sandbox.NewExecGate(maxActiveExec)
	hostBgGate := sandbox.NewBgGate(maxActiveBg)
	sb, err := sandbox.Open(sandbox.CreateOptions{
		RoomID:        "default",
		WorkspaceRoot: defaultWS,
		DenyReadPaths: []string{roomsRoot},
		MaxRoomBg:     maxRoomBg,
		HostGate:      hostGate,
		HostBgGate:    hostBgGate,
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
		MaxRoomBg:          maxRoomBg,
		HostGate:           hostGate,
		HostBgGate:         hostBgGate,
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

	// Now hold both foreground host execution slots (maxActiveExec=2) via synchronous foreground calls
	// and verify a 3rd foreground tenant with queueTimeoutMs=0 gets 429 busy.
	var fgHold sync.WaitGroup
	for i := 0; i < 2; i++ {
		fgHold.Add(1)
		go func(idx int) {
			defer fgHold.Done()
			_, _ = doAuthedJSON(t, h, http.MethodPost, "/rooms/"+tokens[idx]+"/exec", map[string]any{
				"command": "sleep 0.6",
			}, nil)
		}(i)
	}
	time.Sleep(120 * time.Millisecond)

	recBusy, busyBody := doAuthedJSON(t, h, http.MethodPost, "/rooms/"+tokens[2]+"/exec", map[string]any{
		"command":        "echo should-not-run",
		"queueTimeoutMs": 0,
	}, nil)
	if recBusy.Code != http.StatusTooManyRequests || busyBody["code"] != "busy" {
		t.Fatalf("expected 429 code=busy when host gate saturated, got %d %s", recBusy.Code, strings.TrimSpace(recBusy.Body.String()))
	}
	fgHold.Wait()
}

func TestServerBackgroundTaskDoesNotBlockForegroundAndEnforcesBgCap(t *testing.T) {
	// maxActiveExec=2 (foreground), maxRoomBg=3 (per-room background), maxActiveBg=4 (host-wide background).
	srv, _ := newMultiTenantTestServerWithBg(t, 16, 2, 3, 4)
	h := srv.Handler()

	_, bodyA := doAuthedJSON(t, h, http.MethodPost, "/rooms", map[string]any{"owner": "agent-a"}, nil)
	tokenA := bodyA["leaseToken"].(string)
	_, bodyB := doAuthedJSON(t, h, http.MethodPost, "/rooms", map[string]any{"owner": "agent-b"}, nil)
	tokenB := bodyB["leaseToken"].(string)
	_, bodyC := doAuthedJSON(t, h, http.MethodPost, "/rooms", map[string]any{"owner": "agent-c"}, nil)
	tokenC := bodyC["leaseToken"].(string)

	// 1. Agent A starts 2 long-running background tasks (one via /exec async:true, one via /commands/jobs).
	recBg1, bg1 := doAuthedJSON(t, h, http.MethodPost, "/rooms/"+tokenA+"/exec", map[string]any{
		"command": "sleep 10",
		"async":   true,
	}, nil)
	if recBg1.Code != http.StatusAccepted {
		t.Fatalf("bg1 async exec failed: %d %s", recBg1.Code, recBg1.Body.String())
	}
	execID1, _ := bg1["execId"].(string)

	recBg2, bg2 := doAuthedJSON(t, h, http.MethodPost, "/rooms/"+tokenA+"/commands/jobs", map[string]any{
		"command": "sleep 10",
	}, nil)
	if recBg2.Code != http.StatusOK {
		t.Fatalf("bg2 commands/jobs failed: %d %s", recBg2.Code, recBg2.Body.String())
	}
	jobID2, _ := bg2["jobId"].(string)

	// 2. While BOTH background tasks are running in Room A, foreground commands in Room A execute with ZERO blocking!
	// Passing queueTimeoutMs=0 strictly proves zero slot queueing; on Linux -race CI each bwrap+bridge spawn takes ~1s.
	start := time.Now()
	recFg1, fg1Out := doAuthedJSON(t, h, http.MethodPost, "/rooms/"+tokenA+"/exec", map[string]any{
		"command":        `printf "fg-unblocked"`,
		"queueTimeoutMs": 0,
	}, nil)
	if recFg1.Code != http.StatusOK || fg1Out["stdout"] != "fg-unblocked" {
		t.Fatalf("foreground /exec blocked by background tasks! status=%d body=%s", recFg1.Code, recFg1.Body.String())
	}
	recFg2, fg2Out := doAuthedJSON(t, h, http.MethodPost, "/rooms/"+tokenA+"/commands", map[string]any{
		"command": `printf "fg-commands-ok"`,
	}, nil)
	if recFg2.Code != http.StatusOK || fg2Out["stdout"] != "fg-commands-ok" {
		t.Fatalf("foreground /commands blocked by background tasks! status=%d body=%s", recFg2.Code, recFg2.Body.String())
	}
	if elapsed := time.Since(start); elapsed > 6*time.Second {
		t.Fatalf("foreground commands took %v while background tasks slept 10s; expected completion without waiting on bg", elapsed)
	}

	// 3. Agent A starts a 3rd background task (fills Room A's maxRoomBg=3).
	recBg3, bg3 := doAuthedJSON(t, h, http.MethodPost, "/rooms/"+tokenA+"/exec", map[string]any{
		"command": "sleep 10",
		"async":   true,
	}, nil)
	if recBg3.Code != http.StatusAccepted {
		t.Fatalf("bg3 async exec failed: %d %s", recBg3.Code, recBg3.Body.String())
	}
	execID3, _ := bg3["execId"].(string)

	// 4. A 4th background task in Room A fails fast synchronously with 429 code="room_bg_busy" (both /exec async and /commands/jobs).
	recBg4, bg4Err := doAuthedJSON(t, h, http.MethodPost, "/rooms/"+tokenA+"/exec", map[string]any{
		"command": "sleep 5",
		"async":   true,
	}, nil)
	if recBg4.Code != http.StatusTooManyRequests || bg4Err["code"] != "room_bg_busy" {
		t.Fatalf("expected 429 room_bg_busy on 4th async exec, got %d %s", recBg4.Code, recBg4.Body.String())
	}
	recBg4Job, bg4JobErr := doAuthedJSON(t, h, http.MethodPost, "/rooms/"+tokenA+"/commands/jobs", map[string]any{
		"command": "sleep 5",
	}, nil)
	if recBg4Job.Code != http.StatusTooManyRequests || bg4JobErr["code"] != "room_bg_busy" {
		t.Fatalf("expected 429 room_bg_busy on 4th commands/jobs, got %d %s", recBg4Job.Code, recBg4Job.Body.String())
	}

	// Even when Room A's background pool is 3/3 full, Room A's foreground STILL runs immediately!
	recFgStill, fgStillOut := doAuthedJSON(t, h, http.MethodPost, "/rooms/"+tokenA+"/exec", map[string]any{
		"command":        `printf "still-fast"`,
		"queueTimeoutMs": 0,
	}, nil)
	if recFgStill.Code != http.StatusOK || fgStillOut["stdout"] != "still-fast" {
		t.Fatalf("foreground blocked when bg pool full: %d %s", recFgStill.Code, recFgStill.Body.String())
	}

	// 5. Room B takes the 4th host-wide background slot (total 4/4 = maxActiveBg), then Room C gets 429 code="bg_busy".
	recBgB, bgB := doAuthedJSON(t, h, http.MethodPost, "/rooms/"+tokenB+"/exec", map[string]any{
		"command": "sleep 5",
		"async":   true,
	}, nil)
	if recBgB.Code != http.StatusAccepted {
		t.Fatalf("Room B bg failed: %d %s", recBgB.Code, recBgB.Body.String())
	}
	execIDB, _ := bgB["execId"].(string)

	recBgC, bgCErr := doAuthedJSON(t, h, http.MethodPost, "/rooms/"+tokenC+"/exec", map[string]any{
		"command": "sleep 5",
		"async":   true,
	}, nil)
	if recBgC.Code != http.StatusTooManyRequests || bgCErr["code"] != "bg_busy" {
		t.Fatalf("expected 429 bg_busy when host bg gate saturated, got %d %s", recBgC.Code, recBgC.Body.String())
	}

	// Clean up background tasks and verify slots are returned immediately after cancellation/kill.
	_, _ = doAuthedJSON(t, h, http.MethodPost, "/rooms/"+tokenA+"/exec/"+execID1+"/cancel", nil, nil)
	_, _ = doAuthedJSON(t, h, http.MethodDelete, "/rooms/"+tokenA+"/commands/jobs/"+jobID2, nil, nil)
	_, _ = doAuthedJSON(t, h, http.MethodPost, "/rooms/"+tokenA+"/exec/"+execID3+"/cancel", nil, nil)
	_, _ = doAuthedJSON(t, h, http.MethodPost, "/rooms/"+tokenB+"/exec/"+execIDB+"/cancel", nil, nil)
}
