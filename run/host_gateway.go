package run

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"net/http/httputil"
	"net/url"
	pathpkg "path"
	"sort"
	"strings"
	"sync"

	"github.com/BananaLabs-OSS/Pulp/ext"
	"github.com/BananaLabs-OSS/Pulp/internal/manifest"
)

const verifiedPrincipalHeader = "X-Pulp-Verified-Principal"

// ApplicationHTTPRuntime is the optional front-door contract implemented by
// an application runtime that owns an HTTP listener. The address is read only
// after Start succeeds; an empty value means the runtime is not ready.
//
// HTTPAddress may be either host:port or an absolute http(s) URL. A URL path is
// treated as the runtime's base path.
type ApplicationHTTPRuntime interface {
	ApplicationRuntime
	HTTPAddress() string
}

type hostGatewayRoute struct {
	prefix   string
	identity ApplicationIdentity
	router   *AtomicRuntimeRouter
}

// HostGateway is the single public HTTP front door for a pulp.host.toml
// composition. It maps canonical route prefixes to exact application instance
// identities and strips only the matched external prefix before proxying.
type HostGateway struct {
	mu         sync.Mutex
	addr       string
	healthPath string
	logger     *slog.Logger
	routes     []hostGatewayRoute
	transport  http.RoundTripper
	auth       *hostGatewayAuth

	server   *http.Server
	listener net.Listener
	started  bool
	stopped  bool
}

// NewHostGateway resolves every manifest binding to one ready application
// runtime. It fails closed for missing, duplicate, unready, or non-HTTP
// runtimes, so a route can never silently fall through to a sibling app.
func NewHostGateway(addr string, bindings []*manifest.RouteBinding, runtimes []ApplicationRuntime, logger *slog.Logger) (*HostGateway, error) {
	routers := make(map[ApplicationIdentity]*AtomicRuntimeRouter, len(runtimes))
	for _, runtime := range runtimes {
		if runtime != nil {
			routers[runtime.Identity()] = NewAtomicRuntimeRouter(runtime)
		}
	}
	return NewHostGatewayWithRouters(addr, bindings, routers, logger)
}

// NewHostGatewayWithRouters binds routes to live runtime indirection. Each
// request retains its lease through the complete proxy operation.
func NewHostGatewayWithRouters(addr string, bindings []*manifest.RouteBinding, routers map[ApplicationIdentity]*AtomicRuntimeRouter, logger *slog.Logger) (*HostGateway, error) {
	addr = strings.TrimSpace(addr)
	if addr == "" {
		return nil, errors.New("host gateway address is required")
	}
	if logger == nil {
		logger = slog.Default()
	}

	byIdentity := make(map[ApplicationIdentity]*AtomicRuntimeRouter, len(routers))
	for identity, router := range routers {
		if router == nil || router.Current() == nil {
			return nil, errors.New("host gateway runtime is nil")
		}
		if err := identity.validate(); err != nil {
			return nil, fmt.Errorf("host gateway runtime identity: %w", err)
		}
		if _, exists := byIdentity[identity]; exists {
			return nil, fmt.Errorf("host gateway has duplicate runtime target %s", identity)
		}
		if router.Current().Identity() != identity {
			return nil, fmt.Errorf("host gateway router identity %s targets %s", identity, router.Current().Identity())
		}
		byIdentity[identity] = router
	}

	routes := make([]hostGatewayRoute, 0, len(bindings))
	seenPrefixes := make(map[string]ApplicationIdentity, len(bindings))
	for index, binding := range bindings {
		if binding == nil {
			return nil, fmt.Errorf("host gateway route %d is nil", index)
		}
		prefix, err := canonicalGatewayPrefix(binding.Path)
		if err != nil {
			return nil, fmt.Errorf("host gateway route %d: %w", index, err)
		}
		identity := ApplicationIdentity{ApplicationID: binding.Application, InstanceID: binding.Instance}
		if previous, exists := seenPrefixes[prefix]; exists {
			return nil, fmt.Errorf("host gateway route prefix %q is ambiguous between %s and %s", prefix, previous, identity)
		}
		seenPrefixes[prefix] = identity

		router, exists := byIdentity[identity]
		if !exists {
			return nil, fmt.Errorf("host gateway route %q target %s is unavailable", prefix, identity)
		}
		lease, leaseErr := router.Acquire()
		if leaseErr != nil {
			return nil, fmt.Errorf("host gateway route %q target %s is unready: %w", prefix, identity, leaseErr)
		}
		httpRuntime, ok := lease.Runtime.(ApplicationHTTPRuntime)
		if !ok {
			lease.Release()
			return nil, fmt.Errorf("host gateway route %q target %s does not expose HTTP", prefix, identity)
		}
		if _, err := parseGatewayUpstream(httpRuntime.HTTPAddress()); err != nil {
			lease.Release()
			return nil, fmt.Errorf("host gateway route %q target %s is unready: %w", prefix, identity, err)
		}
		lease.Release()

		route := hostGatewayRoute{prefix: prefix, identity: identity, router: router}
		routes = append(routes, route)
	}
	// Longest prefix first makes nested bindings deterministic while exact
	// duplicate prefixes remain forbidden above.
	sort.Slice(routes, func(i, j int) bool {
		if len(routes[i].prefix) == len(routes[j].prefix) {
			return routes[i].prefix < routes[j].prefix
		}
		return len(routes[i].prefix) > len(routes[j].prefix)
	})

	auth, err := newHostGatewayAuthFromEnv(addr)
	if err != nil {
		return nil, err
	}
	gateway := &HostGateway{addr: addr, logger: logger, routes: routes, auth: auth}
	gateway.server = &http.Server{Handler: gateway}
	return gateway, nil
}

// NewSupervisorHostGateway binds a validated host manifest to the exact
// runtime instances currently owned by a running MultiHostSupervisor. The
// snapshot is taken under the supervisor lifecycle lock, preventing the
// gateway from observing a partially started or concurrently stopping host.
func NewSupervisorHostGateway(addr string, hostManifest *manifest.Host, supervisor *MultiHostSupervisor, logger *slog.Logger) (*HostGateway, error) {
	if hostManifest == nil {
		return nil, errors.New("host gateway manifest is required")
	}
	if supervisor == nil {
		return nil, errors.New("host gateway supervisor is required")
	}
	supervisor.mu.Lock()
	if supervisor.state != multiHostRunning {
		supervisor.mu.Unlock()
		return nil, errors.New("host gateway supervisor is not running")
	}
	runtimes := append([]ApplicationRuntime(nil), supervisor.runtimes...)
	supervisor.mu.Unlock()
	gateway, err := NewHostGateway(addr, hostManifest.Routes, runtimes, logger)
	if err != nil {
		return nil, err
	}
	gateway.healthPath = hostManifest.HealthPath
	return gateway, nil
}

func canonicalGatewayPrefix(prefix string) (string, error) {
	prefix = strings.TrimSpace(prefix)
	if prefix == "" || !strings.HasPrefix(prefix, "/") || strings.ContainsAny(prefix, "?#\\") {
		return "", fmt.Errorf("route prefix %q must be an absolute URL path", prefix)
	}
	if pathpkg.Clean(prefix) != prefix || (prefix != "/" && strings.HasSuffix(prefix, "/")) {
		return "", fmt.Errorf("route prefix %q must be canonical", prefix)
	}
	return prefix, nil
}

func parseGatewayUpstream(value string) (*url.URL, error) {
	value = strings.TrimSpace(value)
	if value == "" {
		return nil, errors.New("HTTP address is empty")
	}
	if !strings.Contains(value, "://") {
		value = "http://" + value
	}
	upstream, err := url.Parse(value)
	if err != nil {
		return nil, fmt.Errorf("parse HTTP address: %w", err)
	}
	if (upstream.Scheme != "http" && upstream.Scheme != "https") || upstream.Host == "" || upstream.User != nil || upstream.RawQuery != "" || upstream.Fragment != "" {
		return nil, fmt.Errorf("HTTP address %q must be an http(s) origin with an optional base path", value)
	}
	return upstream, nil
}

func newHostGatewayProxy(route hostGatewayRoute, upstream *url.URL, logger *slog.Logger) *httputil.ReverseProxy {
	proxy := &httputil.ReverseProxy{}
	proxy.FlushInterval = -1
	proxy.ModifyResponse = func(response *http.Response) error {
		if strings.EqualFold(response.Request.Header.Get("Upgrade"), "websocket") {
			logger.Info("host gateway websocket upstream response", "path", response.Request.URL.Path, "status", response.StatusCode, "origin", response.Request.Header.Get("Origin"), "upstream", response.Request.URL.Host)
		}
		return nil
	}
	proxy.Rewrite = func(request *httputil.ProxyRequest) {
		request.SetURL(upstream)
		remainder := stripGatewayPrefix(request.In.URL.Path, route.prefix)
		request.Out.URL.Path = joinGatewayPath(upstream.Path, remainder)
		escapedPrefix := (&url.URL{Path: route.prefix}).EscapedPath()
		escapedRemainder := stripGatewayPrefix(request.In.URL.EscapedPath(), escapedPrefix)
		request.Out.URL.RawPath = joinGatewayPath(upstream.EscapedPath(), escapedRemainder)
		if request.Out.URL.RawPath == request.Out.URL.Path {
			request.Out.URL.RawPath = ""
		}
		request.Out.Host = upstream.Host
		request.SetXForwarded()
		// Preserve the browser's validated public Origin. The scoped WebSocket
		// listener explicitly admits configured public origins after this
		// authenticated edge; replacing it with the private loopback address would
		// make that second boundary reject an otherwise valid upgrade.
		// These are host-owned routing assertions. A client cannot select or
		// impersonate a sibling application by injecting them.
		request.Out.Header.Set("X-Pulp-Application", route.identity.ApplicationID)
		request.Out.Header.Set("X-Pulp-Application-Instance", route.identity.InstanceID)
		request.Out.Header.Set("X-Forwarded-Prefix", route.prefix)
		// The public gateway has already authenticated this request. Carry that
		// assertion across the private loopback hop under a host-only header; the
		// inner HTTP capability consumes it and never exposes this header to a
		// cell. ServeHTTP strips any browser-supplied value before authentication.
		request.Out.Header.Del(verifiedPrincipalHeader)
		if principal := strings.TrimSpace(request.In.Header.Get("X-Pulp-Principal")); principal != "" {
			request.Out.Header.Set(verifiedPrincipalHeader, principal)
		}
	}
	proxy.ErrorHandler = func(writer http.ResponseWriter, request *http.Request, err error) {
		logger.Error("host gateway upstream failed", "path", request.URL.Path, "target", route.identity.String(), "err", err)
		http.Error(writer, "application upstream unavailable", http.StatusBadGateway)
	}
	return proxy
}

func stripGatewayPrefix(path, prefix string) string {
	if prefix == "/" {
		if path == "" {
			return "/"
		}
		return path
	}
	remainder := strings.TrimPrefix(path, prefix)
	if remainder == "" {
		return "/"
	}
	return remainder
}

func joinGatewayPath(base, path string) string {
	if base == "" || base == "/" {
		if path == "" {
			return "/"
		}
		return path
	}
	return strings.TrimSuffix(base, "/") + "/" + strings.TrimPrefix(path, "/")
}

func (g *HostGateway) ServeHTTP(writer http.ResponseWriter, request *http.Request) {
	// This assertion is meaningful only when this gateway creates it for the
	// private application hop. A public caller can never supply one.
	request.Header.Del(verifiedPrincipalHeader)
	request.Header.Del(ext.AuthenticatedCredentialHandoffHeader)
	websocket := strings.EqualFold(request.Header.Get("Upgrade"), "websocket")
	if websocket {
		g.logger.Info("host gateway websocket request", "path", request.URL.Path, "origin", request.Header.Get("Origin"), "forwarded_host", request.Header.Get("X-Forwarded-Host"), "forwarded_proto", request.Header.Get("X-Forwarded-Proto"), "has_cookie", request.Header.Get("Cookie") != "", "has_csrf", request.URL.Query().Get("pulp_csrf") != "")
	}
	if g.healthPath != "" && request.URL.Path == g.healthPath && (request.Method == http.MethodGet || request.Method == http.MethodHead) {
		writer.Header().Set("Content-Type", "application/json")
		writer.Header().Set("Cache-Control", "no-store")
		writer.WriteHeader(http.StatusOK)
		if request.Method != http.MethodHead {
			_, _ = writer.Write([]byte("{\"status\":\"healthy\"}\n"))
		}
		return
	}
	if g.auth != nil {
		if g.auth.handlePublic(writer, request) {
			return
		}
		principal, admission := g.auth.authorizeAdmission(request)
		ok := principal != ""
		if !admission {
			principal, ok = g.auth.authorize(writer, request)
		} else if !ok {
			http.Error(writer, "unauthorized", http.StatusUnauthorized)
		}
		if !ok {
			if websocket {
				g.logger.Warn("host gateway websocket authorization rejected", "path", request.URL.Path)
			}
			return
		}
		if websocket {
			g.logger.Info("host gateway websocket authorized", "path", request.URL.Path, "principal", principal)
		}
		// The gateway is the only authority allowed to make this assertion.
		request.Header.Del("Authorization")
		request.Header.Del("Cookie")
		request.Header.Del("X-Pulp-CSRF")
		request.Header.Del("X-Pulp-Principal")
		request.Header.Set("X-Pulp-Principal", principal)
		query := request.URL.Query()
		query.Del("pulp_csrf")
		request.URL.RawQuery = query.Encode()
	} else {
		// Without a configured public authenticator there is no account
		// assertion to forward. In particular, never upgrade a caller-supplied
		// principal into a trusted private-hop assertion.
		request.Header.Del("X-Pulp-Principal")
	}
	if !websocket {
		reference, release, err := ext.LeaseAuthenticatedCredential(request.Context())
		if err != nil {
			http.Error(writer, "credential handoff unavailable", http.StatusServiceUnavailable)
			return
		}
		defer release()
		if reference != "" {
			request.Header.Set(ext.AuthenticatedCredentialHandoffHeader, reference)
		}
	}
	for index := range g.routes {
		route := &g.routes[index]
		if gatewayPrefixMatches(route.prefix, request.URL.Path) {
			lease, err := route.router.Acquire()
			if err != nil {
				http.Error(writer, "application upstream unavailable", http.StatusServiceUnavailable)
				return
			}
			defer lease.Release()
			httpRuntime, ok := lease.Runtime.(ApplicationHTTPRuntime)
			if !ok {
				http.Error(writer, "application upstream unavailable", http.StatusServiceUnavailable)
				return
			}
			upstream, err := parseGatewayUpstream(httpRuntime.HTTPAddress())
			if err != nil {
				g.logger.Warn("host gateway target is unready", "target", route.identity.String(), "err", err)
				http.Error(writer, "application upstream unavailable", http.StatusServiceUnavailable)
				return
			}
			proxy := newHostGatewayProxy(*route, upstream, g.logger)
			proxy.Transport = g.transport
			if websocket {
				g.logger.Info("host gateway websocket proxying", "path", request.URL.Path, "target", route.identity.String(), "upstream", upstream.String())
			}
			proxy.ServeHTTP(writer, request)
			return
		}
	}
	http.NotFound(writer, request)
}

func gatewayPrefixMatches(prefix, path string) bool {
	if prefix == "/" {
		return strings.HasPrefix(path, "/")
	}
	return path == prefix || strings.HasPrefix(path, prefix+"/")
}

// Start binds the gateway and begins serving. It returns after the listener is
// ready. Cancelling ctx triggers a graceful shutdown.
func (g *HostGateway) Start(ctx context.Context) error {
	g.mu.Lock()
	if g.started {
		g.mu.Unlock()
		return errors.New("host gateway is already started")
	}
	if g.stopped {
		g.mu.Unlock()
		return errors.New("host gateway is stopped")
	}
	listener, err := net.Listen("tcp", g.addr)
	if err != nil {
		g.mu.Unlock()
		return fmt.Errorf("host gateway listen %s: %w", g.addr, err)
	}
	g.listener = listener
	g.started = true
	g.mu.Unlock()

	go func() {
		if err := g.server.Serve(listener); err != nil && !errors.Is(err, http.ErrServerClosed) {
			g.logger.Error("host gateway serve failed", "err", err)
		}
	}()
	go func() {
		<-ctx.Done()
		_ = g.Shutdown(context.Background())
	}()
	return nil
}

// Addr reports the bound listener address after Start. Before Start it returns
// the configured address.
func (g *HostGateway) Addr() string {
	g.mu.Lock()
	defer g.mu.Unlock()
	if g.listener != nil {
		return g.listener.Addr().String()
	}
	return g.addr
}

// Shutdown gracefully stops the front door. It is idempotent.
func (g *HostGateway) Shutdown(ctx context.Context) error {
	g.mu.Lock()
	if g.stopped {
		g.mu.Unlock()
		return nil
	}
	if !g.started {
		g.mu.Unlock()
		return nil
	}
	g.stopped = true
	server := g.server
	g.mu.Unlock()
	return server.Shutdown(ctx)
}
