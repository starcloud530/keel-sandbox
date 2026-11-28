package sandbox

import (
	"bufio"
	"context"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

func TestEgressBlocksSSRFTargets(t *testing.T) {
	var hits atomic.Int32
	secretSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		hits.Add(1)
		_, _ = io.WriteString(w, "TOP_SECRET_INTERNAL")
	}))
	defer secretSrv.Close()

	u, err := url.Parse(secretSrv.URL)
	if err != nil {
		t.Fatal(err)
	}
	port := u.Port()

	proxy, err := StartEgressProxy(EgressConfig{ListenTCP: true})
	if err != nil {
		t.Fatal(err)
	}
	defer proxy.Close()

	proxyURL, _ := url.Parse(proxy.HTTPProxyURL())
	client := &http.Client{
		Transport: &http.Transport{Proxy: http.ProxyURL(proxyURL)},
		Timeout:   3 * time.Second,
	}

	blockedURLs := []string{
		fmt.Sprintf("http://127.0.0.1:%s/secret", port),
		fmt.Sprintf("http://localhost:%s/secret", port),
		fmt.Sprintf("http://[::1]:%s/secret", port),
		"http://169.254.169.254/opc/v2/instance/",
		"http://10.0.0.1/internal",
		"http://172.16.0.1/internal",
		"http://192.168.1.1/internal",
		"http://100.64.0.1/cgnat",
	}
	for _, target := range blockedURLs {
		resp, err := client.Get(target)
		if err != nil {
			t.Fatalf("GET %s unexpected transport err: %v", target, err)
		}
		_ = resp.Body.Close()
		if resp.StatusCode != http.StatusForbidden {
			t.Fatalf("GET %s expected 403 Forbidden, got %d", target, resp.StatusCode)
		}
	}

	// Verify HTTPS CONNECT tunnel is also blocked for loopback and cloud metadata.
	for _, connectHost := range []string{"127.0.0.1:" + port, "169.254.169.254:443", "[::1]:443"} {
		conn, err := net.DialTimeout("tcp", proxyURL.Host, 2*time.Second)
		if err != nil {
			t.Fatal(err)
		}
		_, _ = fmt.Fprintf(conn, "CONNECT %s HTTP/1.1\r\nHost: %s\r\n\r\n", connectHost, connectHost)
		br := bufio.NewReader(conn)
		statusLine, err := br.ReadString('\n')
		_ = conn.Close()
		if err != nil {
			t.Fatalf("CONNECT %s read status: %v", connectHost, err)
		}
		if !strings.Contains(statusLine, "403") {
			t.Fatalf("CONNECT %s expected 403, got %q", connectHost, statusLine)
		}
	}

	if hits.Load() != 0 {
		t.Fatalf("internal secret server was hit %d times!", hits.Load())
	}
}

func TestEgressBlocksDNSRebindingAndMappedIPv6(t *testing.T) {
	var dialed atomic.Int32
	proxy, err := StartEgressProxy(EgressConfig{
		ListenTCP: true,
		LookupIP: func(_ context.Context, host string) ([]netip.Addr, error) {
			switch host {
			case "rebind-loop.example.com":
				return []netip.Addr{
					netip.MustParseAddr("93.184.216.34"),
					netip.MustParseAddr("127.0.0.1"),
				}, nil
			case "mapped-imds.example.com":
				return []netip.Addr{
					netip.MustParseAddr("::ffff:169.254.169.254"),
				}, nil
			default:
				return nil, fmt.Errorf("unexpected host %s", host)
			}
		},
		DialTCP: func(_ context.Context, _ netip.AddrPort) (net.Conn, error) {
			dialed.Add(1)
			return nil, fmt.Errorf("should never dial")
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	defer proxy.Close()

	proxyURL, _ := url.Parse(proxy.HTTPProxyURL())
	client := &http.Client{
		Transport: &http.Transport{Proxy: http.ProxyURL(proxyURL)},
		Timeout:   3 * time.Second,
	}

	for _, u := range []string{"http://rebind-loop.example.com/x", "http://mapped-imds.example.com/x"} {
		resp, err := client.Get(u)
		if err != nil {
			t.Fatalf("%s err: %v", u, err)
		}
		_ = resp.Body.Close()
		if resp.StatusCode != http.StatusForbidden {
			t.Fatalf("%s want 403 got %d", u, resp.StatusCode)
		}
	}
	if dialed.Load() != 0 {
		t.Fatalf("expected 0 dials on rebind/mapped-ipv6, got %d", dialed.Load())
	}
}

func TestEgressPublicForwardAndDomainAllowlist(t *testing.T) {
	// In-memory upstream server backed by a custom listener (deterministic, offline-safe).
	upLn, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer upLn.Close()
	upSrv := &http.Server{
		Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			_, _ = fmt.Fprintf(w, "ok:%s:%s", r.Host, r.URL.Path)
		}),
	}
	go func() { _ = upSrv.Serve(upLn) }()
	defer upSrv.Close()

	publicIP := netip.MustParseAddr("93.184.216.34")

	// 1. Default mode (AllowDomains empty): public host succeeds, literal private still blocked.
	openProxy, err := StartEgressProxy(EgressConfig{
		ListenTCP: true,
		LookupIP: func(_ context.Context, _ string) ([]netip.Addr, error) {
			return []netip.Addr{publicIP}, nil
		},
		DialTCP: func(ctx context.Context, ap netip.AddrPort) (net.Conn, error) {
			if ap.Addr() != publicIP {
				return nil, fmt.Errorf("unexpected addr %s", ap)
			}
			var d net.Dialer
			return d.DialContext(ctx, "tcp", upLn.Addr().String())
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	defer openProxy.Close()

	openURL, _ := url.Parse(openProxy.HTTPProxyURL())
	openClient := &http.Client{Transport: &http.Transport{Proxy: http.ProxyURL(openURL)}}

	resp, err := openClient.Get("http://example.org/ping")
	if err != nil {
		t.Fatal(err)
	}
	body, _ := io.ReadAll(resp.Body)
	_ = resp.Body.Close()
	if resp.StatusCode != 200 || string(body) != "ok:example.org:/ping" {
		t.Fatalf("open proxy got %d %q", resp.StatusCode, string(body))
	}

	// Test HTTPS CONNECT tunnel forwarding over the validated public dialer.
	conn, err := net.DialTimeout("tcp", openURL.Host, 2*time.Second)
	if err != nil {
		t.Fatal(err)
	}
	_, _ = io.WriteString(conn, "CONNECT example.org:443 HTTP/1.1\r\nHost: example.org:443\r\n\r\n")
	br := bufio.NewReader(conn)
	line, err := br.ReadString('\n')
	if err != nil || !strings.Contains(line, "200") {
		_ = conn.Close()
		t.Fatalf("CONNECT expected 200, got %q err=%v", line, err)
	}
	// Drain remaining empty header line of CONNECT 200 response
	_, _ = br.ReadString('\n')
	_, _ = io.WriteString(conn, "GET /tunneled HTTP/1.1\r\nHost: example.org\r\nConnection: close\r\n\r\n")
	tunneledBytes, _ := io.ReadAll(br)
	_ = conn.Close()
	if !strings.Contains(string(tunneledBytes), "ok:example.org:/tunneled") {
		t.Fatalf("CONNECT tunnel payload mismatch: %q", string(tunneledBytes))
	}

	// 2. Domain allowlist active: exact + subdomain allowed, suffix-spoof & unlisted rejected.
	allowProxy, err := StartEgressProxy(EgressConfig{
		AllowDomains: []string{"github.com"},
		ListenTCP:    true,
		LookupIP: func(_ context.Context, host string) ([]netip.Addr, error) {
			if host == "rebind.github.com" {
				return []netip.Addr{netip.MustParseAddr("127.0.0.1")}, nil
			}
			return []netip.Addr{publicIP}, nil
		},
		DialTCP: func(ctx context.Context, _ netip.AddrPort) (net.Conn, error) {
			var d net.Dialer
			return d.DialContext(ctx, "tcp", upLn.Addr().String())
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	defer allowProxy.Close()

	allowURL, _ := url.Parse(allowProxy.HTTPProxyURL())
	allowClient := &http.Client{Transport: &http.Transport{Proxy: http.ProxyURL(allowURL)}}

	for _, okURL := range []string{"http://github.com/repo", "http://api.github.com/v1"} {
		r, err := allowClient.Get(okURL)
		if err != nil {
			t.Fatal(err)
		}
		_ = r.Body.Close()
		if r.StatusCode != 200 {
			t.Fatalf("%s expected 200 got %d", okURL, r.StatusCode)
		}
	}
	for _, badURL := range []string{
		"http://evilgithub.com/repo", // suffix spoof
		"http://npmjs.org/pkg",       // unlisted domain
		"http://93.184.216.34/raw",   // raw IP bypassed domain allowlist
		"http://rebind.github.com/x", // allowlisted domain resolving to 127.0.0.1 still blocked!
	} {
		r, err := allowClient.Get(badURL)
		if err != nil {
			t.Fatal(err)
		}
		_ = r.Body.Close()
		if r.StatusCode != http.StatusForbidden {
			t.Fatalf("%s expected 403 got %d", badURL, r.StatusCode)
		}
	}
}

func TestNetnsBridgeUnixForwarding(t *testing.T) {
	sockPath, sockDir, err := NewPrivateUnixSocketPath("testbridge")
	if err != nil {
		t.Fatal(err)
	}
	proxy, err := StartEgressProxy(EgressConfig{
		ListenUnix: sockPath,
		CleanupDir: sockDir,
		ListenTCP:  false,
	})
	if err != nil {
		t.Fatal(err)
	}
	defer proxy.Close()

	outFile := filepath.Join(t.TempDir(), "proxy_env.txt")
	code := RunNetnsBridge([]string{
		"--unix", sockPath,
		"--",
		"/bin/sh", "-c", "printf '%s' \"$HTTP_PROXY\" > " + shellQuote(outFile),
	})
	if code != 0 {
		t.Fatalf("RunNetnsBridge exited %d", code)
	}
	got, err := os.ReadFile(outFile)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(string(got), "http://127.0.0.1:") {
		t.Fatalf("expected HTTP_PROXY set by bridge, got %q", string(got))
	}
}
