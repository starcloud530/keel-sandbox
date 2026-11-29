package sandbox

import (
	"context"
	"crypto/tls"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/netip"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"
)

// ErrEgressBlocked indicates a destination was rejected by the egress policy.
var ErrEgressBlocked = errors.New("出网目标被沙箱策略拦截")

// EgressConfig configures the host-side controlled egress proxy.
type EgressConfig struct {
	// AllowDomains restricts outbound hosts when non-empty.
	// Entries match exact hostnames or subdomains (e.g. "github.com" or ".github.com").
	// Empty means public destinations are allowed while loopback/private/link-local/metadata IPs remain blocked.
	AllowDomains []string
	// ListenUnix creates a Unix domain socket listener at this path when non-empty (used by Linux bwrap --unshare-net).
	ListenUnix string
	// CleanupDir optional directory removed on Close (e.g. private /tmp socket parent).
	CleanupDir string
	// ListenTCP binds 127.0.0.1:0 when true (used by macOS Seatbelt and local controlled proxy).
	ListenTCP bool
	// Credentials optional out-of-sandbox credential store for /__keel_egress/{name} header brokering.
	Credentials *CredentialStore
	// TLSClientConfig optional custom TLS root CAs for outbound gateway requests (tests).
	TLSClientConfig *tls.Config
	// LookupIP optional override for DNS resolution in tests.
	LookupIP func(ctx context.Context, host string) ([]netip.Addr, error)
	// DialTCP optional raw dialer after IP validation (for deterministic tests without real external network).
	DialTCP func(ctx context.Context, addr netip.AddrPort) (net.Conn, error)
}

// EgressProxy is a host-side HTTP + HTTPS CONNECT proxy with SSRF and DNS-rebinding protection.
type EgressProxy struct {
	cfg           EgressConfig
	allowDomains  []string
	hostIPs       map[netip.Addr]bool
	httpTransport *http.Transport

	unixLn  net.Listener
	tcpLn   net.Listener
	tcpPort int
	srv     *http.Server

	closeOnce sync.Once
}

// NewPrivateUnixSocketPath creates a short, 0700-protected directory under /tmp
// so Unix domain socket paths stay well below the 104-byte sockaddr_un limit and avoid /tmp races.
func NewPrivateUnixSocketPath(id string) (sockPath string, cleanupDir string, err error) {
	dir, err := os.MkdirTemp("/tmp", "keel-eg-"+shortToken(id)+"-")
	if err != nil {
		return "", "", err
	}
	if err := os.Chmod(dir, 0o700); err != nil {
		_ = os.RemoveAll(dir)
		return "", "", err
	}
	return filepath.Join(dir, "p.sock"), dir, nil
}

func shortToken(s string) string {
	out := make([]byte, 0, 8)
	for i := 0; i < len(s) && len(out) < 8; i++ {
		c := s[i]
		if (c >= 'a' && c <= 'z') || (c >= '0' && c <= '9') {
			out = append(out, c)
		}
	}
	if len(out) == 0 {
		return "sbx"
	}
	return string(out)
}
func StartEgressProxy(cfg EgressConfig) (*EgressProxy, error) {
	p := &EgressProxy{
		cfg:          cfg,
		allowDomains: normalizeDomains(cfg.AllowDomains),
		hostIPs:      localInterfaceIPs(),
	}
	transport := &http.Transport{
		DialContext:           p.safeDialContext,
		TLSClientConfig:       cfg.TLSClientConfig,
		ForceAttemptHTTP2:     false,
		MaxIdleConns:          64,
		IdleConnTimeout:       30 * time.Second,
		TLSHandshakeTimeout:   10 * time.Second,
		ExpectContinueTimeout: 1 * time.Second,
		Proxy:                 nil, // never chain ambient host proxy implicitly
	}
	p.srv = &http.Server{
		Handler:           http.HandlerFunc(p.serveHTTP),
		ReadHeaderTimeout: 15 * time.Second,
	}
	p.httpTransport = transport

	if cfg.ListenUnix != "" {
		if err := os.MkdirAll(filepath.Dir(cfg.ListenUnix), 0o700); err != nil {
			return nil, fmt.Errorf("创建出口代理目录失败: %w", err)
		}
		_ = os.Remove(cfg.ListenUnix)
		uln, err := net.Listen("unix", cfg.ListenUnix)
		if err != nil {
			return nil, fmt.Errorf("监听出口代理 Unix Socket 失败: %w", err)
		}
		if err := os.Chmod(cfg.ListenUnix, 0o600); err != nil {
			_ = uln.Close()
			return nil, fmt.Errorf("设置出口代理 Socket 权限失败: %w", err)
		}
		p.unixLn = uln
		go func() { _ = p.srv.Serve(uln) }()
	}

	if cfg.ListenTCP {
		tln, err := net.Listen("tcp", "127.0.0.1:0")
		if err != nil {
			p.Close()
			return nil, fmt.Errorf("监听出口代理本地端口失败: %w", err)
		}
		p.tcpLn = tln
		if tcpAddr, ok := tln.Addr().(*net.TCPAddr); ok {
			p.tcpPort = tcpAddr.Port
		}
		go func() { _ = p.srv.Serve(tln) }()
	}

	return p, nil
}

// UnixSocket returns the host Unix socket path if enabled.
func (p *EgressProxy) UnixSocket() string {
	if p == nil {
		return ""
	}
	return p.cfg.ListenUnix
}

// TCPPort returns the bound 127.0.0.1 TCP port if enabled.
func (p *EgressProxy) TCPPort() int {
	if p == nil {
		return 0
	}
	return p.tcpPort
}

// HTTPProxyURL returns http://127.0.0.1:<port> when TCP listener is active.
func (p *EgressProxy) HTTPProxyURL() string {
	if p == nil || p.tcpPort <= 0 {
		return ""
	}
	return fmt.Sprintf("http://127.0.0.1:%d", p.tcpPort)
}

// Close stops listeners and removes any Unix socket file.
func (p *EgressProxy) Close() {
	if p == nil {
		return
	}
	p.closeOnce.Do(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		defer cancel()
		_ = p.srv.Shutdown(ctx)
		if p.unixLn != nil {
			_ = p.unixLn.Close()
		}
		if p.tcpLn != nil {
			_ = p.tcpLn.Close()
		}
		if p.cfg.ListenUnix != "" {
			_ = os.Remove(p.cfg.ListenUnix)
		}
		if p.cfg.CleanupDir != "" {
			_ = os.RemoveAll(p.cfg.CleanupDir)
		}
	})
}

func (p *EgressProxy) serveHTTP(w http.ResponseWriter, r *http.Request) {
	if r.Method == http.MethodConnect {
		p.handleConnect(w, r)
		return
	}
	if isGatewayLoopbackRequest(r) {
		p.handleCredentialGateway(w, r)
		return
	}
	p.handleHTTP(w, r)
}

func (p *EgressProxy) handleConnect(w http.ResponseWriter, r *http.Request) {
	target := r.Host
	if !strings.Contains(target, ":") {
		target += ":443"
	}
	ctx, cancel := context.WithTimeout(r.Context(), 15*time.Second)
	defer cancel()

	upConn, err := p.safeDialContext(ctx, "tcp", target)
	if err != nil {
		status := http.StatusBadGateway
		if errors.Is(err, ErrEgressBlocked) {
			status = http.StatusForbidden
		}
		http.Error(w, err.Error(), status)
		return
	}

	hj, ok := w.(http.Hijacker)
	if !ok {
		_ = upConn.Close()
		http.Error(w, "hijack unsupported", http.StatusInternalServerError)
		return
	}
	clientConn, buf, err := hj.Hijack()
	if err != nil {
		_ = upConn.Close()
		return
	}
	_, _ = io.WriteString(clientConn, "HTTP/1.1 200 Connection Established\r\n\r\n")
	if buf != nil && buf.Reader.Buffered() > 0 {
		b := make([]byte, buf.Reader.Buffered())
		n, _ := buf.Read(b)
		if n > 0 {
			_, _ = upConn.Write(b[:n])
		}
	}
	go pipeHalfClose(upConn, clientConn)
	pipeHalfClose(clientConn, upConn)
}

func pipeHalfClose(dst, src net.Conn) {
	_, _ = io.Copy(dst, src)
	if cw, ok := dst.(interface{ CloseWrite() error }); ok {
		_ = cw.CloseWrite()
	} else {
		_ = dst.Close()
	}
}

func (p *EgressProxy) handleHTTP(w http.ResponseWriter, r *http.Request) {
	if r.URL == nil || !r.URL.IsAbs() || (r.URL.Scheme != "http" && r.URL.Scheme != "https") {
		http.Error(w, "仅支持绝对 http/https 代理请求", http.StatusBadRequest)
		return
	}
	outReq := r.Clone(r.Context())
	outReq.RequestURI = ""
	stripHopHeaders(outReq.Header)

	resp, err := p.httpTransport.RoundTrip(outReq)
	if err != nil {
		status := http.StatusBadGateway
		if errors.Is(err, ErrEgressBlocked) {
			status = http.StatusForbidden
		}
		http.Error(w, err.Error(), status)
		return
	}
	defer resp.Body.Close()

	stripHopHeaders(resp.Header)
	for k, vals := range resp.Header {
		for _, v := range vals {
			w.Header().Add(k, v)
		}
	}
	w.WriteHeader(resp.StatusCode)
	_, _ = io.Copy(w, resp.Body)
}

// safeDialContext validates domain allowlist and resolves+checks every candidate IP
// immediately before connecting to the literal IP:port (preventing DNS rebinding).
func (p *EgressProxy) safeDialContext(ctx context.Context, network, address string) (net.Conn, error) {
	host, portStr, err := net.SplitHostPort(address)
	if err != nil {
		return nil, fmt.Errorf("%w: 目标地址非法 %q", ErrEgressBlocked, address)
	}
	portNum, err := strconv.Atoi(portStr)
	if err != nil || portNum <= 0 || portNum > 65535 {
		return nil, fmt.Errorf("%w: 端口非法 %q", ErrEgressBlocked, portStr)
	}
	cleanHost := strings.TrimSuffix(strings.ToLower(strings.TrimSpace(host)), ".")
	if cleanHost == "" {
		return nil, fmt.Errorf("%w: 空主机名", ErrEgressBlocked)
	}

	if err := p.checkHostAllowlist(cleanHost); err != nil {
		return nil, err
	}

	addrs, err := p.resolveAddrs(ctx, cleanHost)
	if err != nil {
		return nil, err
	}
	if len(addrs) == 0 {
		return nil, fmt.Errorf("%w: 无法解析目标地址 %s", ErrEgressBlocked, cleanHost)
	}

	// Reject if ANY resolved address falls in a forbidden internal/metadata range.
	for _, addr := range addrs {
		if reason := p.forbiddenReason(addr); reason != "" {
			return nil, fmt.Errorf("%w: %s (%s -> %s)", ErrEgressBlocked, reason, cleanHost, addr.String())
		}
	}

	var lastErr error
	for _, addr := range addrs {
		ap := netip.AddrPortFrom(addr.Unmap(), uint16(portNum))
		var conn net.Conn
		if p.cfg.DialTCP != nil {
			conn, err = p.cfg.DialTCP(ctx, ap)
		} else {
			var d net.Dialer
			d.Timeout = 10 * time.Second
			conn, err = d.DialContext(ctx, network, ap.String())
		}
		if err == nil {
			return conn, nil
		}
		lastErr = err
	}
	return nil, lastErr
}

func (p *EgressProxy) checkHostAllowlist(host string) error {
	if host == "localhost" || strings.HasSuffix(host, ".localhost") || strings.HasSuffix(host, ".local") || strings.HasSuffix(host, ".internal") {
		return fmt.Errorf("%w: 禁止访问本地或内网域名 %s", ErrEgressBlocked, host)
	}
	if len(p.allowDomains) == 0 {
		return nil
	}
	// Literal IP is rejected when domain allowlist is active unless explicitly listed.
	for _, pat := range p.allowDomains {
		if host == pat {
			return nil
		}
		if strings.HasSuffix(host, "."+pat) {
			return nil
		}
	}
	return fmt.Errorf("%w: 域名 %s 不在出网白名单", ErrEgressBlocked, host)
}

func (p *EgressProxy) resolveAddrs(ctx context.Context, host string) ([]netip.Addr, error) {
	if ip, err := netip.ParseAddr(host); err == nil {
		return []netip.Addr{ip.Unmap()}, nil
	}
	if p.cfg.LookupIP != nil {
		return p.cfg.LookupIP(ctx, host)
	}
	ips, err := net.DefaultResolver.LookupIPAddr(ctx, host)
	if err != nil {
		return nil, err
	}
	out := make([]netip.Addr, 0, len(ips))
	for _, item := range ips {
		if addr, ok := netip.AddrFromSlice(item.IP); ok {
			out = append(out, addr.Unmap())
		}
	}
	return out, nil
}

var (
	cgnatPrefix     = netip.MustParsePrefix("100.64.0.0/10")
	benchmarkPrefix = netip.MustParsePrefix("198.18.0.0/15")
	ietfProtoPrefix = netip.MustParsePrefix("192.0.0.0/24")
	docNet1Prefix   = netip.MustParsePrefix("192.0.2.0/24")
	docNet2Prefix   = netip.MustParsePrefix("198.51.100.0/24")
	docNet3Prefix   = netip.MustParsePrefix("203.0.113.0/24")
	reservedClassE  = netip.MustParsePrefix("240.0.0.0/4")
	docIPv6Prefix   = netip.MustParsePrefix("2001:db8::/32")
)

// IsForbiddenEgressAddr checks whether an IP address belongs to loopback, private,
// link-local, cloud metadata (169.254.169.254), CGNAT, or reserved ranges.
func IsForbiddenEgressAddr(raw netip.Addr) string {
	if !raw.IsValid() {
		return "无效 IP"
	}
	ip := raw.Unmap()
	if ip.IsLoopback() {
		return "禁止访问本机回环地址"
	}
	if ip.IsUnspecified() {
		return "禁止访问未指定地址"
	}
	if ip.IsLinkLocalUnicast() || ip.IsLinkLocalMulticast() {
		return "禁止访问链路本地或云元数据地址"
	}
	if ip.IsPrivate() {
		return "禁止访问内网私有地址"
	}
	if ip.IsMulticast() {
		return "禁止访问组播地址"
	}
	if ip.Is4() {
		if cgnatPrefix.Contains(ip) || benchmarkPrefix.Contains(ip) ||
			ietfProtoPrefix.Contains(ip) || docNet1Prefix.Contains(ip) ||
			docNet2Prefix.Contains(ip) || docNet3Prefix.Contains(ip) ||
			reservedClassE.Contains(ip) {
			return "禁止访问保留或运营商内网地址"
		}
	} else if docIPv6Prefix.Contains(ip) {
		return "禁止访问保留 IPv6 地址"
	}
	return ""
}

func (p *EgressProxy) forbiddenReason(raw netip.Addr) string {
	ip := raw.Unmap()
	if reason := IsForbiddenEgressAddr(ip); reason != "" {
		return reason
	}
	if p.hostIPs[ip] {
		return "禁止访问宿主机自身网卡地址"
	}
	return ""
}

func normalizeDomains(in []string) []string {
	seen := map[string]bool{}
	var out []string
	for _, d := range in {
		d = strings.ToLower(strings.TrimSpace(d))
		d = strings.TrimPrefix(d, "*.")
		d = strings.TrimPrefix(d, ".")
		d = strings.TrimSuffix(d, ".")
		if d == "" || seen[d] {
			continue
		}
		seen[d] = true
		out = append(out, d)
	}
	return out
}

func localInterfaceIPs() map[netip.Addr]bool {
	out := map[netip.Addr]bool{}
	addrs, err := net.InterfaceAddrs()
	if err != nil {
		return out
	}
	for _, a := range addrs {
		var ip net.IP
		switch v := a.(type) {
		case *net.IPNet:
			ip = v.IP
		case *net.IPAddr:
			ip = v.IP
		}
		if parsed, ok := netip.AddrFromSlice(ip); ok {
			out[parsed.Unmap()] = true
		}
	}
	return out
}

var hopHeaders = []string{
	"Connection",
	"Proxy-Connection",
	"Keep-Alive",
	"Proxy-Authenticate",
	"Proxy-Authorization",
	"Te",
	"Trailer",
	"Transfer-Encoding",
	"Upgrade",
}

func stripHopHeaders(h http.Header) {
	if c := h.Get("Connection"); c != "" {
		for _, f := range strings.Split(c, ",") {
			if f = strings.TrimSpace(f); f != "" {
				h.Del(f)
			}
		}
	}
	for _, k := range hopHeaders {
		h.Del(k)
	}
}
