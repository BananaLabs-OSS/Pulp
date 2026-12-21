package run

import (
	"encoding/json"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/BananaLabs-OSS/Pulp/ext"
	"github.com/BananaLabs-OSS/Pulp/internal/manifest"
	jwtlib "github.com/golang-jwt/jwt/v5"
)

func TestHostGatewayAdmissionBearerIsExactAndHostLocal(t *testing.T) {
	secret := []byte("world-admission-test-secret-material-000000")
	token, err := jwtlib.NewWithClaims(jwtlib.SigningMethodHS256, jwtlib.MapClaims{
		"iss": "github.com/BananaLabs-OSS/Pulp-ext-jwt", "aud": "identity.jwt.hs256",
		"exp": time.Now().Add(time.Minute).Unix(), "account_id": "account-one",
	}).SignedString(secret)
	if err != nil {
		t.Fatal(err)
	}
	origin, _ := url.Parse("https://app.test")
	auth := &hostGatewayAuth{listenerIP: net.ParseIP("172.16.0.10"), origins: map[string]*url.URL{"https://app.test": origin}, admissionPath: "/api/shell/world/stream", admissionKey: secret}
	request := httptest.NewRequest(http.MethodGet, "http://172.16.0.10/api/shell/world/stream?admission_token="+url.QueryEscape(token), nil)
	request.RemoteAddr = "172.16.0.10:45123"
	request.Header.Set("Upgrade", "websocket")
	request.Header.Set("Origin", "https://app.test")
	principal, handled := auth.authorizeAdmission(request)
	if !handled || principal != "account-one" {
		t.Fatalf("admission = %q, %v", principal, handled)
	}
	auth.proxyIP = net.ParseIP("172.16.0.1")
	request.RemoteAddr = "172.16.0.1:45123"
	if principal, handled = auth.authorizeAdmission(request); !handled || principal != "" {
		t.Fatalf("remote admission = %q, %v", principal, handled)
	}
	request.URL.RawQuery = ""
	if principal, handled = auth.authorizeAdmission(request); handled || principal != "" {
		t.Fatalf("ordinary browser websocket was claimed as admission = %q, %v", principal, handled)
	}
	request.URL.RawQuery = "admission_token=invalid"
	request.URL.Path = "/other"
	if principal, handled = auth.authorizeAdmission(request); handled || principal != "" {
		t.Fatalf("unrelated route = %q, %v", principal, handled)
	}
}

func TestHostGatewayBananaAuthLoginSessionAndPrincipal(t *testing.T) {
	identity := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/profiles/account-one" {
			http.Error(w, "profile not found", http.StatusNotFound)
			return
		}
		if r.URL.Path != "/auth/session" || r.Header.Get("Authorization") != "Bearer account-token" {
			http.Error(w, "unauthorized", http.StatusUnauthorized)
			return
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"valid": true, "account_id": "account-one", "username": "test-user", "display_name": "test-user"})
	}))
	defer identity.Close()
	identityURL, _ := url.Parse(identity.URL)

	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if got := r.Header.Get("X-Pulp-Principal"); got != "account-one" {
			t.Errorf("principal = %q", got)
		}
		if got := r.Header.Get(verifiedPrincipalHeader); got != "account-one" {
			t.Errorf("verified private-hop principal = %q", got)
		}
		if r.Header.Get("Authorization") != "" || r.Header.Get("Cookie") != "" || r.Header.Get("X-Pulp-CSRF") != "" {
			t.Errorf("credentials reached application: %#v", r.Header)
		}
		reference := r.Header.Get(ext.AuthenticatedCredentialHandoffHeader)
		proof, ok := ext.ConsumeAuthenticatedCredentialHandoff(reference, "account-one")
		if !ok || proof.Authorization != "Bearer account-token" || proof.Principal != "account-one" {
			t.Error("verified native authentication evidence did not reach the private hop")
		}
		if _, ok := ext.ConsumeAuthenticatedCredentialHandoff(reference, "account-one"); ok {
			t.Error("native credential handoff replayed")
		}
		w.WriteHeader(http.StatusNoContent)
	}))
	defer upstream.Close()
	runtime := &hostGatewayTestRuntime{identity: ApplicationIdentity{ApplicationID: "app", InstanceID: "default"}, address: upstream.URL}

	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	addr := listener.Addr().String()
	_ = listener.Close()
	t.Setenv("PULP_HTTP_AUTH", "bananaauth")
	t.Setenv("PULP_HTTP_ORIGIN", "https://app.test")
	t.Setenv("PULP_HTTP_TRUST_PROXY", "127.0.0.1")
	t.Setenv("PULP_HTTP_IDENTITY_URL", "http://"+identityURL.Host+"/auth/session")
	t.Setenv("PULP_HTTP_SESSION_KEY_FILE", t.TempDir()+"/session.key")
	gateway, err := NewHostGateway(addr, []*manifest.RouteBinding{{Path: "/", Application: "app", Instance: "default"}}, []ApplicationRuntime{runtime}, nil)
	if err != nil {
		t.Fatal(err)
	}
	gateway.auth.proxyIP = net.ParseIP("192.0.2.1")

	login := httptest.NewRequest(http.MethodGet, hostGatewayLoginPath, nil)
	login.RemoteAddr = "192.0.2.1:1000"
	login.Header.Set("X-Forwarded-Proto", "https")
	login.Header.Set("X-Forwarded-Host", "app.test")
	loginResult := httptest.NewRecorder()
	gateway.ServeHTTP(loginResult, login)
	if loginResult.Code != http.StatusOK || !strings.Contains(loginResult.Body.String(), "Sign in with your BananaAuth identity") {
		t.Fatalf("login = %d %q", loginResult.Code, loginResult.Body.String())
	}

	session := httptest.NewRequest(http.MethodPost, hostGatewaySessionPath, nil)
	session.RemoteAddr = "192.0.2.1:1000"
	session.Header.Set("X-Forwarded-Proto", "https")
	session.Header.Set("X-Forwarded-Host", "app.test")
	session.Header.Set("Origin", "https://app.test")
	session.Header.Set("Authorization", "Bearer account-token")
	sessionResult := httptest.NewRecorder()
	gateway.ServeHTTP(sessionResult, session)
	if sessionResult.Code != http.StatusNoContent {
		t.Fatalf("session = %d %q", sessionResult.Code, sessionResult.Body.String())
	}
	var cookies []*http.Cookie
	for _, cookie := range sessionResult.Result().Cookies() {
		cookies = append(cookies, cookie)
	}
	if len(cookies) != 2 {
		t.Fatalf("cookies = %#v", cookies)
	}
	identityRequest := httptest.NewRequest(http.MethodGet, "https://app.test"+hostGatewaySessionPath, nil)
	identityRequest.RemoteAddr = "192.0.2.1:1000"
	identityRequest.Header.Set("X-Forwarded-Proto", "https")
	identityRequest.Header.Set("X-Forwarded-Host", "app.test")
	for _, cookie := range cookies {
		identityRequest.AddCookie(cookie)
	}
	identityResult := httptest.NewRecorder()
	gateway.ServeHTTP(identityResult, identityRequest)
	if identityResult.Code != http.StatusOK || !strings.Contains(identityResult.Body.String(), `"display_name":"test-user"`) || !strings.Contains(identityResult.Body.String(), `"account_id":"account-one"`) {
		t.Fatalf("identity = %d %q", identityResult.Code, identityResult.Body.String())
	}

	request := httptest.NewRequest(http.MethodGet, "https://app.test/", nil)
	request.RemoteAddr = "192.0.2.1:1000"
	request.Header.Set("X-Forwarded-Proto", "https")
	request.Header.Set("X-Forwarded-Host", "app.test")
	request.Header.Set("X-Pulp-Principal", "attacker")
	request.Header.Set("Authorization", "Bearer leaked")
	for _, cookie := range cookies {
		request.AddCookie(cookie)
	}
	result := httptest.NewRecorder()
	gateway.ServeHTTP(result, request)
	if result.Code != http.StatusNoContent {
		t.Fatalf("authorized request = %d %q", result.Code, result.Body.String())
	}
}

func TestHostGatewayBananaAuthRedirectsHTMLAndRejectsAPIs(t *testing.T) {
	auth := &hostGatewayAuth{origin: "https://app.test", origins: map[string]*url.URL{}, proxyIP: net.ParseIP("192.0.2.1"), now: time.Now}
	for _, test := range []struct {
		accept string
		want   int
	}{
		{accept: "text/html", want: http.StatusSeeOther},
		{accept: "application/json", want: http.StatusUnauthorized},
	} {
		request := httptest.NewRequest(http.MethodGet, "https://app.test/private", nil)
		request.RemoteAddr = "192.0.2.1:1000"
		request.Header.Set("X-Forwarded-Proto", "https")
		request.Header.Set("X-Forwarded-Host", "app.test")
		request.Header.Set("Accept", test.accept)
		auth.origins["https://app.test"], _ = url.Parse("https://app.test")
		result := httptest.NewRecorder()
		auth.authorize(result, request)
		if result.Code != test.want {
			t.Fatalf("accept %q status = %d, want %d", test.accept, result.Code, test.want)
		}
	}
}

func TestHostGatewayAuthAcceptsSecureForwardedWebSocketTransport(t *testing.T) {
	auth := &hostGatewayAuth{
		origins: map[string]*url.URL{"https://app.test": mustURL(t, "https://app.test")},
		proxyIP: net.ParseIP("192.0.2.1"),
	}
	request := httptest.NewRequest(http.MethodGet, "https://app.test/api/world", nil)
	request.RemoteAddr = "192.0.2.1:1000"
	request.Header.Set("Upgrade", "websocket")
	request.Header.Set("X-Forwarded-Proto", "wss")
	request.Header.Set("X-Forwarded-Host", "app.test")
	if !auth.validTransport(request) {
		t.Fatal("secure forwarded WebSocket transport was rejected")
	}
	request.Header.Set("Upgrade", "")
	if auth.validTransport(request) {
		t.Fatal("wss without a WebSocket upgrade was accepted")
	}
}

func mustURL(t *testing.T, value string) *url.URL {
	t.Helper()
	parsed, err := url.Parse(value)
	if err != nil {
		t.Fatal(err)
	}
	return parsed
}
