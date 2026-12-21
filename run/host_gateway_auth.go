package run

import (
	"context"
	"crypto/aes"
	"crypto/cipher"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/BananaLabs-OSS/Pulp/ext"
	jwtlib "github.com/golang-jwt/jwt/v5"
)

const (
	hostGatewaySessionCookie = "__Host-pulp_session"
	hostGatewayCSRFCookie    = "__Host-pulp_csrf"
	hostGatewayLoginPath     = "/_pulp/auth/login"
	hostGatewaySessionPath   = "/_pulp/auth/session"
	hostGatewayLogoutPath    = "/_pulp/auth/logout"
	hostGatewayKeyMagic      = "PULP-HOST-GATEWAY-SESSION-V1\x00"
)

type hostGatewayClaims struct {
	Principal  string `json:"principal"`
	CSRF       string `json:"csrf"`
	Credential string `json:"credential"`
	Expires    int64  `json:"expires"`
}

type hostGatewayIdentityCache struct {
	principal string
	until     time.Time
}

type hostGatewayAuth struct {
	key            [32]byte
	origin         string
	origins        map[string]*url.URL
	proxyIP        net.IP
	identityURL    *url.URL
	identityClient *http.Client
	cacheMu        sync.Mutex
	identityCache  map[[32]byte]hostGatewayIdentityCache
	now            func() time.Time
	listenerIP     net.IP
	admissionPath  string
	admissionKey   []byte
}

func newHostGatewayAuthFromEnv(addr string) (*hostGatewayAuth, error) {
	mode := strings.TrimSpace(os.Getenv("PULP_HTTP_AUTH"))
	if mode != "bananaauth" {
		return nil, nil
	}
	host, _, err := net.SplitHostPort(addr)
	if err != nil {
		return nil, fmt.Errorf("host gateway auth: parse listener: %w", err)
	}
	listenerIP := net.ParseIP(host)
	origin := strings.TrimSuffix(strings.TrimSpace(os.Getenv("PULP_HTTP_ORIGIN")), "/")
	origins, err := parseHostGatewayOrigins(origin, os.Getenv("PULP_HTTP_ORIGINS"))
	if err != nil {
		return nil, err
	}
	proxyIP := net.ParseIP(strings.TrimSpace(os.Getenv("PULP_HTTP_TRUST_PROXY")))
	if proxyIP == nil || proxyIP.IsUnspecified() || proxyIP.IsMulticast() {
		return nil, errors.New("host gateway auth: PULP_HTTP_TRUST_PROXY must be one exact loopback or private IP")
	}
	if proxyIP.IsLoopback() {
		if listenerIP == nil || !listenerIP.IsLoopback() {
			return nil, errors.New("host gateway auth: a loopback trusted proxy requires a loopback listener")
		}
	} else if !proxyIP.IsPrivate() || listenerIP == nil || !listenerIP.IsPrivate() || listenerIP.IsLoopback() {
		return nil, errors.New("host gateway auth: a private trusted proxy requires an explicit private-IP listener")
	}
	identityURL, err := url.Parse(strings.TrimSpace(os.Getenv("PULP_HTTP_IDENTITY_URL")))
	if err != nil || identityURL.Scheme != "http" && identityURL.Scheme != "https" || identityURL.User != nil || identityURL.RawQuery != "" || identityURL.Fragment != "" || identityURL.Path != "/auth/session" {
		return nil, errors.New("host gateway auth: PULP_HTTP_IDENTITY_URL must be an exact /auth/session URL")
	}
	identityIP := net.ParseIP(identityURL.Hostname())
	if identityIP == nil || !identityIP.IsLoopback() && !identityIP.IsPrivate() {
		return nil, errors.New("host gateway auth: BananaAuth identity URL must use an exact loopback or private IP")
	}
	key, err := loadHostGatewaySessionKey(strings.TrimSpace(os.Getenv("PULP_HTTP_SESSION_KEY_FILE")))
	if err != nil {
		return nil, err
	}
	auth := &hostGatewayAuth{
		key: key, origin: origin, origins: origins, proxyIP: proxyIP, identityURL: identityURL,
		identityClient: &http.Client{Timeout: 5 * time.Second, CheckRedirect: func(*http.Request, []*http.Request) error { return errors.New("identity redirect rejected") }},
		identityCache:  make(map[[32]byte]hostGatewayIdentityCache), now: time.Now, listenerIP: listenerIP,
	}
	admissionPath := strings.TrimSpace(os.Getenv("PULP_HTTP_ADMISSION_PATH"))
	admissionKey := strings.TrimSpace(os.Getenv("PULP_HTTP_ADMISSION_HS256_SECRET"))
	if admissionPath != "" || admissionKey != "" {
		if admissionPath == "" || admissionPath[0] != '/' || strings.ContainsAny(admissionPath, "?#") || len(admissionKey) < 32 {
			return nil, errors.New("host gateway auth: admission requires one exact path and an HS256 secret of at least 32 bytes")
		}
		auth.admissionPath, auth.admissionKey = admissionPath, []byte(admissionKey)
	}
	return auth, nil
}

func (a *hostGatewayAuth) authorizeAdmission(request *http.Request) (string, bool) {
	// Admission is an additional host-local authentication mechanism for a
	// carrier sidecar, not a replacement for the ordinary browser session on
	// the same route. Only claim the request when it explicitly presents an
	// admission token; cookie-authenticated WebSockets continue through the
	// regular authorization path below.
	if a.admissionPath == "" || request.URL.Path != a.admissionPath || request.URL.Query().Get("admission_token") == "" || !strings.EqualFold(request.Header.Get("Upgrade"), "websocket") {
		return "", false
	}
	remoteHost, _, err := net.SplitHostPort(request.RemoteAddr)
	remoteIP := net.ParseIP(remoteHost)
	if err != nil || remoteIP == nil || !remoteIP.IsLoopback() && !remoteIP.IsPrivate() || remoteIP.Equal(a.proxyIP) {
		return "", true
	}
	if _, ok := a.origins[strings.TrimSuffix(request.Header.Get("Origin"), "/")]; !ok {
		return "", true
	}
	token := request.URL.Query().Get("admission_token")
	claims := jwtlib.MapClaims{}
	parsed, err := jwtlib.ParseWithClaims(token, claims, func(value *jwtlib.Token) (any, error) {
		if value.Method != jwtlib.SigningMethodHS256 {
			return nil, errors.New("admission signing method rejected")
		}
		return a.admissionKey, nil
	}, jwtlib.WithIssuer("github.com/BananaLabs-OSS/Pulp-ext-jwt"), jwtlib.WithAudience("identity.jwt.hs256"), jwtlib.WithExpirationRequired())
	if err != nil || !parsed.Valid {
		return "", true
	}
	principal, _ := claims["account_id"].(string)
	if principal == "" || len(principal) > 256 || strings.ContainsAny(principal, "\r\n") {
		return "", true
	}
	return principal, true
}

func parseHostGatewayOrigins(primary, additional string) (map[string]*url.URL, error) {
	values := []string{primary}
	if strings.TrimSpace(additional) != "" {
		values = append(values, strings.Split(additional, ",")...)
	}
	if primary == "" || len(values) > 16 {
		return nil, errors.New("host gateway auth: one to sixteen public HTTPS origins are required")
	}
	result := make(map[string]*url.URL, len(values))
	for _, value := range values {
		value = strings.TrimSuffix(strings.TrimSpace(value), "/")
		u, err := url.Parse(value)
		if err != nil || u.Scheme != "https" || u.Host == "" || u.Path != "" || u.RawQuery != "" || u.Fragment != "" || u.User != nil {
			return nil, errors.New("host gateway auth: public origins must be exact HTTPS origins")
		}
		result[value] = u
	}
	return result, nil
}

func loadHostGatewaySessionKey(path string) ([32]byte, error) {
	var key [32]byte
	if path == "" || !filepath.IsAbs(path) {
		return key, errors.New("host gateway auth: PULP_HTTP_SESSION_KEY_FILE must be absolute")
	}
	if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
		return key, fmt.Errorf("host gateway auth: create key directory: %w", err)
	}
	body, err := os.ReadFile(path)
	if err == nil {
		if len(body) == len(hostGatewayKeyMagic)+len(key) && string(body[:len(hostGatewayKeyMagic)]) == hostGatewayKeyMagic {
			copy(key[:], body[len(hostGatewayKeyMagic):])
			return key, nil
		}
		// Reuse the ext-http key format so switching between single and multi-app
		// hosting does not destroy the operator's existing durable key.
		const oldMagic = "PULP-HTTP-SESSION-V1\x00"
		if len(body) == len(oldMagic)+len(key) && string(body[:len(oldMagic)]) == oldMagic {
			copy(key[:], body[len(oldMagic):])
			return key, nil
		}
		return key, errors.New("host gateway auth: invalid session key")
	}
	if !os.IsNotExist(err) {
		return key, fmt.Errorf("host gateway auth: read session key: %w", err)
	}
	if _, err = rand.Read(key[:]); err != nil {
		return key, fmt.Errorf("host gateway auth: entropy: %w", err)
	}
	f, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0600)
	if err != nil {
		return key, fmt.Errorf("host gateway auth: create session key: %w", err)
	}
	_, writeErr := f.Write(append([]byte(hostGatewayKeyMagic), key[:]...))
	closeErr := f.Close()
	if writeErr != nil {
		return key, writeErr
	}
	return key, closeErr
}

func (a *hostGatewayAuth) handlePublic(w http.ResponseWriter, r *http.Request) bool {
	switch r.URL.Path {
	case hostGatewayLoginPath:
		if r.Method != http.MethodGet {
			http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		} else {
			w.Header().Set("Content-Type", "text/html; charset=utf-8")
			w.Header().Set("Cache-Control", "no-store")
			w.Header().Set("Content-Security-Policy", "default-src 'none'; connect-src 'self'; script-src 'unsafe-inline'; style-src 'unsafe-inline'; base-uri 'none'; form-action 'none'; frame-ancestors 'none'")
			_, _ = io.WriteString(w, hostGatewayBananaAuthLoginPage)
		}
		return true
	case hostGatewaySessionPath:
		if r.Method == http.MethodGet {
			a.handleIdentity(w, r)
			return true
		}
		if r.Method != http.MethodPost {
			http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
			return true
		}
		if !a.validTransport(r) || !a.validOrigin(r) {
			http.Error(w, "forbidden origin", http.StatusForbidden)
			return true
		}
		credential := r.Header.Get("Authorization")
		principal, ok := a.resolveIdentity(r.Context(), credential, false)
		if !ok {
			http.Error(w, "invalid BananaAuth session", http.StatusUnauthorized)
			return true
		}
		a.issueSession(w, principal, credential)
		return true
	case hostGatewayLogoutPath:
		return a.handleLogout(w, r)
	default:
		return false
	}
}

func (a *hostGatewayAuth) handleIdentity(w http.ResponseWriter, r *http.Request) {
	if !a.validTransport(r) {
		http.Error(w, "untrusted transport", http.StatusForbidden)
		return
	}
	cookie, err := r.Cookie(hostGatewaySessionCookie)
	if err != nil {
		http.Error(w, "authentication required", http.StatusUnauthorized)
		return
	}
	claims, ok := a.open(cookie.Value)
	if !ok || a.now().Unix() >= claims.Expires {
		a.clearSession(w)
		http.Error(w, "authentication required", http.StatusUnauthorized)
		return
	}
	principal, valid := a.resolveIdentity(r.Context(), claims.Credential, true)
	if !valid || principal != claims.Principal {
		a.clearSession(w)
		http.Error(w, "authentication required", http.StatusUnauthorized)
		return
	}
	displayName := principal
	profileURL := *a.identityURL
	profileURL.Path = "/profiles/" + url.PathEscape(principal)
	req, _ := http.NewRequestWithContext(r.Context(), http.MethodGet, profileURL.String(), nil)
	// The profile projection is private BananaAuth data. Reuse the credential
	// already validated above for this bounded server-to-server lookup; without
	// it BananaAuth rejects the request and the UI falls back to the opaque
	// account ID instead of the person's display name.
	req.Header.Set("Authorization", claims.Credential)
	if response, requestErr := a.identityClient.Do(req); requestErr == nil {
		defer response.Body.Close()
		var profile struct {
			DisplayName string `json:"display_name"`
		}
		if response.StatusCode == http.StatusOK && json.NewDecoder(io.LimitReader(response.Body, 64<<10)).Decode(&profile) == nil && strings.TrimSpace(profile.DisplayName) != "" {
			displayName = strings.TrimSpace(profile.DisplayName)
		}
	}
	if displayName == principal {
		// A profile is optional. BananaAuth's authenticated session projection
		// still carries the canonical username, so presentation code never has
		// to render an opaque account identifier merely because the user has not
		// created a separate public profile record.
		req, _ := http.NewRequestWithContext(r.Context(), http.MethodGet, a.identityURL.String(), nil)
		req.Header.Set("Authorization", claims.Credential)
		if response, requestErr := a.identityClient.Do(req); requestErr == nil {
			defer response.Body.Close()
			var identity struct {
				DisplayName string `json:"display_name"`
				Username    string `json:"username"`
			}
			if response.StatusCode == http.StatusOK && json.NewDecoder(io.LimitReader(response.Body, 64<<10)).Decode(&identity) == nil {
				if value := strings.TrimSpace(identity.DisplayName); value != "" && value != principal {
					displayName = value
				} else if value := strings.TrimSpace(identity.Username); value != "" {
					displayName = value
				}
			}
		}
	}
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	_ = json.NewEncoder(w).Encode(map[string]string{"account_id": principal, "display_name": displayName})
}

func (a *hostGatewayAuth) authorize(w http.ResponseWriter, r *http.Request) (string, bool) {
	if !a.validTransport(r) {
		http.Error(w, "untrusted transport", http.StatusForbidden)
		return "", false
	}
	cookie, err := r.Cookie(hostGatewaySessionCookie)
	if err != nil {
		return a.requireLogin(w, r)
	}
	claims, ok := a.open(cookie.Value)
	if !ok || a.now().Unix() >= claims.Expires {
		a.clearSession(w)
		return a.requireLogin(w, r)
	}
	principal, valid := a.resolveIdentity(r.Context(), claims.Credential, true)
	if !valid || principal != claims.Principal {
		a.clearSession(w)
		return a.requireLogin(w, r)
	}
	unsafe := r.Method != http.MethodGet && r.Method != http.MethodHead && r.Method != http.MethodOptions
	websocket := strings.EqualFold(r.Header.Get("Upgrade"), "websocket")
	presented := r.Header.Get("X-Pulp-CSRF")
	if websocket {
		presented = r.URL.Query().Get("pulp_csrf")
	}
	if (unsafe || websocket) && (!a.validOrigin(r) || presented != claims.CSRF) {
		http.Error(w, "csrf rejected", http.StatusForbidden)
		return "", false
	}
	*r = *r.WithContext(ext.WithAuthenticatedCredential(r.Context(), ext.AuthenticatedCredential{Principal: claims.Principal, Origin: a.origin, Issuer: a.identityURL.Scheme + "://" + a.identityURL.Host, Authorization: claims.Credential}))
	return claims.Principal, true
}

func (a *hostGatewayAuth) requireLogin(w http.ResponseWriter, r *http.Request) (string, bool) {
	if r.Method == http.MethodGet && strings.Contains(r.Header.Get("Accept"), "text/html") {
		http.Redirect(w, r, hostGatewayLoginPath, http.StatusSeeOther)
	} else {
		http.Error(w, "authentication required", http.StatusUnauthorized)
	}
	return "", false
}

func (a *hostGatewayAuth) issueSession(w http.ResponseWriter, principal, credential string) {
	csrfBytes := make([]byte, 24)
	if _, err := rand.Read(csrfBytes); err != nil {
		http.Error(w, "session unavailable", http.StatusServiceUnavailable)
		return
	}
	expires := a.now().Add(30 * 24 * time.Hour)
	value, err := a.seal(hostGatewayClaims{Principal: principal, CSRF: base64.RawURLEncoding.EncodeToString(csrfBytes), Credential: credential, Expires: expires.Unix()})
	if err != nil {
		http.Error(w, "session unavailable", http.StatusServiceUnavailable)
		return
	}
	claims, _ := a.open(value)
	http.SetCookie(w, &http.Cookie{Name: hostGatewaySessionCookie, Value: value, Path: "/", Secure: true, HttpOnly: true, SameSite: http.SameSiteStrictMode, Expires: expires})
	http.SetCookie(w, &http.Cookie{Name: hostGatewayCSRFCookie, Value: claims.CSRF, Path: "/", Secure: true, SameSite: http.SameSiteStrictMode, Expires: expires})
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(http.StatusNoContent)
}

func (a *hostGatewayAuth) handleLogout(w http.ResponseWriter, r *http.Request) bool {
	if r.Method != http.MethodPost || !a.validTransport(r) || !a.validOrigin(r) {
		http.Error(w, "forbidden", http.StatusForbidden)
		return true
	}
	cookie, err := r.Cookie(hostGatewaySessionCookie)
	if err != nil {
		a.clearSession(w)
		w.WriteHeader(http.StatusNoContent)
		return true
	}
	claims, ok := a.open(cookie.Value)
	if !ok || r.Header.Get("X-Pulp-CSRF") != claims.CSRF {
		a.clearSession(w)
		http.Error(w, "csrf rejected", http.StatusForbidden)
		return true
	}
	logoutURL := *a.identityURL
	logoutURL.Path = "/auth/logout"
	req, _ := http.NewRequestWithContext(r.Context(), http.MethodPost, logoutURL.String(), nil)
	req.Header.Set("Authorization", claims.Credential)
	if response, err := a.identityClient.Do(req); err == nil {
		_, _ = io.Copy(io.Discard, io.LimitReader(response.Body, 4096))
		response.Body.Close()
	}
	a.clearSession(w)
	w.WriteHeader(http.StatusNoContent)
	return true
}

func (a *hostGatewayAuth) clearSession(w http.ResponseWriter) {
	for _, name := range []string{hostGatewaySessionCookie, hostGatewayCSRFCookie} {
		http.SetCookie(w, &http.Cookie{Name: name, Value: "", Path: "/", Secure: true, HttpOnly: name == hostGatewaySessionCookie, SameSite: http.SameSiteStrictMode, MaxAge: -1, Expires: time.Unix(1, 0)})
	}
}

func (a *hostGatewayAuth) seal(claims hostGatewayClaims) (string, error) {
	body, err := json.Marshal(claims)
	if err != nil {
		return "", err
	}
	block, err := aes.NewCipher(a.key[:])
	if err != nil {
		return "", err
	}
	gcm, err := cipher.NewGCM(block)
	if err != nil {
		return "", err
	}
	nonce := make([]byte, gcm.NonceSize())
	if _, err = rand.Read(nonce); err != nil {
		return "", err
	}
	return base64.RawURLEncoding.EncodeToString(gcm.Seal(nonce, nonce, body, []byte(a.origin))), nil
}

func (a *hostGatewayAuth) open(value string) (hostGatewayClaims, bool) {
	var claims hostGatewayClaims
	sealed, err := base64.RawURLEncoding.DecodeString(value)
	block, blockErr := aes.NewCipher(a.key[:])
	if err != nil || blockErr != nil {
		return claims, false
	}
	gcm, err := cipher.NewGCM(block)
	if err != nil || len(sealed) < gcm.NonceSize() {
		return claims, false
	}
	body, err := gcm.Open(nil, sealed[:gcm.NonceSize()], sealed[gcm.NonceSize():], []byte(a.origin))
	if err != nil || len(body) > 8192 || json.Unmarshal(body, &claims) != nil || !validHostGatewayPrincipal(claims.Principal) || claims.CSRF == "" || claims.Credential == "" {
		return hostGatewayClaims{}, false
	}
	return claims, true
}

func (a *hostGatewayAuth) resolveIdentity(ctx context.Context, credential string, allowCache bool) (string, bool) {
	if !strings.HasPrefix(credential, "Bearer ") || len(credential) > 4096 || strings.TrimSpace(credential) != credential {
		return "", false
	}
	cacheKey := sha256Bytes(credential)
	if allowCache {
		a.cacheMu.Lock()
		cached, found := a.identityCache[cacheKey]
		a.cacheMu.Unlock()
		if found && a.now().Before(cached.until) {
			return cached.principal, true
		}
	}
	req, _ := http.NewRequestWithContext(ctx, http.MethodGet, a.identityURL.String(), nil)
	req.Header.Set("Authorization", credential)
	response, err := a.identityClient.Do(req)
	if err != nil {
		return "", false
	}
	defer response.Body.Close()
	if response.StatusCode != http.StatusOK {
		_, _ = io.Copy(io.Discard, io.LimitReader(response.Body, 4096))
		return "", false
	}
	var result struct {
		AccountID   string `json:"account_id"`
		DisplayName string `json:"display_name"`
		Username    string `json:"username"`
		Valid       bool   `json:"valid"`
	}
	if json.NewDecoder(io.LimitReader(response.Body, 4097)).Decode(&result) != nil || !result.Valid || !validHostGatewayPrincipal(result.AccountID) {
		return "", false
	}
	a.cacheMu.Lock()
	a.identityCache[cacheKey] = hostGatewayIdentityCache{principal: result.AccountID, until: a.now().Add(30 * time.Second)}
	a.cacheMu.Unlock()
	return result.AccountID, true
}

func sha256Bytes(value string) [32]byte {
	return sha256.Sum256([]byte(value))
}

func validHostGatewayPrincipal(value string) bool {
	if value == "" || len(value) > 128 {
		return false
	}
	for _, r := range value {
		if r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' || r >= '0' && r <= '9' || r == '-' || r == '_' {
			continue
		}
		return false
	}
	return true
}

func (a *hostGatewayAuth) validOrigin(r *http.Request) bool {
	origin := strings.TrimSuffix(strings.TrimSpace(r.Header.Get("Origin")), "/")
	_, ok := a.origins[origin]
	return ok
}

func (a *hostGatewayAuth) validTransport(r *http.Request) bool {
	host, _, err := net.SplitHostPort(r.RemoteAddr)
	peer := net.ParseIP(host)
	forwardedProto := strings.ToLower(strings.TrimSpace(r.Header.Get("X-Forwarded-Proto")))
	secureForwarded := forwardedProto == "https" || (forwardedProto == "wss" && strings.EqualFold(r.Header.Get("Upgrade"), "websocket"))
	if err != nil || peer == nil || !peer.Equal(a.proxyIP) || !secureForwarded {
		return false
	}
	forwardedHost := r.Header.Get("X-Forwarded-Host")
	for _, origin := range a.origins {
		if forwardedHost == origin.Host {
			return true
		}
	}
	return false
}

const hostGatewayBananaAuthLoginPage = `<!doctype html><html lang="en"><head><meta charset="utf-8"><meta name="viewport" content="width=device-width,initial-scale=1"><title>Sign in</title><style>body{margin:0;background:#0d0f12;color:#e7e9ec;font:15px system-ui;display:grid;min-height:100vh;place-items:center}main{width:min(28rem,calc(100% - 2rem))}input,button{box-sizing:border-box;width:100%;padding:.8rem;margin:.35rem 0;background:#15191f;color:inherit;border:1px solid #303742;border-radius:.35rem}button{cursor:pointer}.secondary{background:transparent}small{display:block;color:#9ba4b0;min-height:1.4rem;margin-top:.5rem}</style></head><body><main><h1>Sign in</h1><p>Sign in with your BananaAuth identity.</p><input id="email" type="email" autocomplete="email" placeholder="Email" autofocus><input id="username" autocomplete="username" placeholder="Username (new accounts)"><input id="password" type="password" autocomplete="current-password" placeholder="Password"><button id="login">Sign in</button><button id="register" class="secondary">Create account</button><small id="status"></small></main><script>const e=document.querySelector('#email'),u=document.querySelector('#username'),p=document.querySelector('#password'),s=document.querySelector('#status'),buttons=[document.querySelector('#login'),document.querySelector('#register')];async function submit(path){buttons.forEach(b=>b.disabled=true);s.textContent=path.endsWith('register')?'Creating account…':'Signing in…';try{const r=await fetch(path,{method:'POST',headers:{'Content-Type':'application/json'},body:JSON.stringify({email:e.value,username:u.value,password:p.value})});const body=await r.json();p.value='';if(!r.ok||!body.access_token)throw new Error(body.message||body.error||'Authentication failed');const x=await fetch('/_pulp/auth/session',{method:'POST',headers:{Authorization:'Bearer '+body.access_token}});if(!x.ok)throw new Error(await x.text());location.replace('/')}catch(error){s.textContent=String(error.message||error);buttons.forEach(b=>b.disabled=false)}}buttons[0].onclick=()=>submit('/auth/login');buttons[1].onclick=()=>submit('/auth/register');</script></body></html>`
