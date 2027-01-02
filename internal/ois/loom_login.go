package ois

import (
	"crypto/rand"
	"crypto/sha256"
	"embed"
	"encoding/base64"
	"encoding/hex"
	"html/template"
	"mime"
	"net"
	"net/http"
	"net/url"
	"regexp"
	"slices"
	"strings"
	"time"
)

const (
	loginLifetime = 8 * time.Hour
	codeLifetime  = time.Minute
	loginLimit    = 4096
)

//go:embed loom_login.html
var loginFiles embed.FS

var (
	loginPage     = template.Must(template.ParseFS(loginFiles, "loom_login.html"))
	loginVerifier = regexp.MustCompile(`^[a-zA-Z0-9._~-]{43,128}$`)
	loginState    = regexp.MustCompile(`^[a-fA-F0-9]{64}$`)
)

// The public origin is configured, never reconstructed from proxy headers.
// HTTP is only for a direct connection from a loopback peer.
func (l *loomLogin) secure(r *http.Request) bool {
	if r.TLS != nil {
		return l.config.Issuer == "https://"+r.Host
	}
	host, _, err := net.SplitHostPort(r.RemoteAddr)
	return err == nil && net.ParseIP(host).IsLoopback() && l.config.Issuer == "http://"+r.Host
}

func (l *loomLogin) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Referrer-Policy", "no-referrer")
	w.Header().Set("X-Frame-Options", "DENY")
	if !l.secure(r) || r.URL.EscapedPath() != r.URL.Path ||
		(r.URL.Path != "/loom-login/authorize" && (r.URL.RawQuery != "" || r.URL.ForceQuery)) {
		http.Error(w, "Invalid login request", http.StatusForbidden)
		return
	}
	if r.Method == http.MethodPost {
		r.Body = http.MaxBytesReader(w, r.Body, 8<<10)
		media, _, err := mime.ParseMediaType(r.Header.Get("Content-Type"))
		if r.URL.Path == "/loom-login/exchange" {
			if err != nil || media != "application/json" || len(r.Header.Values("Origin")) != 0 || r.Header.Get("Sec-Fetch-Site") != "" {
				http.Error(w, "Backend JSON request required", http.StatusForbidden)
				return
			}
			l.exchange(w, r)
			return
		}
		// Even an origin allowed for the other OIS APIs cannot sign in or
		// sign out on behalf of the browser.
		site := r.Header.Get("Sec-Fetch-Site")
		if len(r.Header.Values("Origin")) != 1 || r.Header.Get("Origin") != l.config.Issuer || site != "" && site != "same-origin" {
			http.Error(w, "Same-origin form required", http.StatusForbidden)
			return
		}
		if err != nil || media != "application/x-www-form-urlencoded" || r.ParseForm() != nil {
			http.Error(w, "Invalid form", http.StatusBadRequest)
			return
		}
	} else if r.Method != http.MethodGet || r.URL.Path == "/loom-login/logout" || r.URL.Path == "/loom-login/exchange" {
		http.Error(w, "Method not allowed", http.StatusMethodNotAllowed)
		return
	}
	l.browser(w, r)
}

func (l *loomLogin) authorization(raw string) (url.Values, bool) {
	if len(raw) > 4096 {
		return nil, false
	}
	q, err := url.ParseQuery(raw)
	if err != nil || len(q) != 5 {
		return nil, false
	}
	for _, values := range q {
		if len(values) != 1 {
			return nil, false
		}
	}
	client, ok := l.config.Clients[q.Get("client_id")]
	challenge, err := base64.RawURLEncoding.Strict().DecodeString(q.Get("code_challenge"))
	return q, ok && slices.Contains(client.RedirectURIs, q.Get("redirect_uri")) &&
		loginState.MatchString(q.Get("state")) && q.Get("code_challenge_method") == "S256" &&
		err == nil && len(challenge) == sha256.Size && len(q.Get("code_challenge")) == 43
}

func loginNonce() string {
	var b [32]byte
	rand.Read(b[:])
	return hex.EncodeToString(b[:])
}

func (l *loomLogin) browser(w http.ResponseWriter, r *http.Request) {
	var q url.Values
	if r.URL.Path == "/loom-login/authorize" {
		var ok bool
		if q, ok = l.authorization(r.URL.RawQuery); !ok {
			http.Error(w, "Invalid authorization request", http.StatusBadRequest)
			return
		}
	}
	cookie := http.Cookie{Name: "loom_login", Path: "/loom-login/", Secure: r.TLS != nil, HttpOnly: true, SameSite: http.SameSiteLaxMode}
	if cookie.Secure {
		cookie.Name, cookie.Path = "__Host-loom_login", "/"
	}
	var key string
	if cookies := r.CookiesNamed(cookie.Name); len(cookies) == 1 {
		key = secretDigest(cookies[0].Value)
	}
	if r.URL.Path == "/loom-login/logout" {
		if err := l.logout(r.Context(), key); err != nil {
			http.Error(w, "Login unavailable", http.StatusServiceUnavailable)
			return
		}
		cookie.MaxAge = -1
		http.SetCookie(w, &cookie)
		http.Redirect(w, r, "/loom-login/", http.StatusSeeOther)
		return
	}

	var subject string
	if r.Method == http.MethodPost {
		if len(r.PostForm) == 1 && len(r.PostForm["token"]) == 1 {
			subject = l.config.credentials[secretDigest(r.PostForm.Get("token"))]
		}
		if subject == "" {
			l.render(w, q, "", http.StatusUnauthorized)
			return
		}
		cookie.Value, cookie.MaxAge = loginNonce(), int(loginLifetime/time.Second)
	}
	current, code, err := l.issue(r.Context(), key, subject, cookie.Value, q)
	if err != nil {
		http.Error(w, "Login unavailable", http.StatusServiceUnavailable)
		return
	}
	if subject != "" {
		http.SetCookie(w, &cookie)
		if q == nil {
			http.Redirect(w, r, "/loom-login/", http.StatusSeeOther)
			return
		}
	}
	if code != "" {
		http.Redirect(w, r, q.Get("redirect_uri")+"?code="+code+"&state="+q.Get("state"), http.StatusSeeOther)
		return
	}
	l.render(w, q, current, http.StatusOK)
}

func (l *loomLogin) exchange(w http.ResponseWriter, r *http.Request) {
	var req map[string]string
	if readJSON(w, r, &req) != nil || len(req) != 5 || !loginState.MatchString(req["code"]) || !loginVerifier.MatchString(req["code_verifier"]) {
		writeJSON(w, 400, map[string]string{"error": "invalid_request"})
		return
	}
	client, ok := l.config.Clients[req["client_id"]]
	if !ok || !matchesEnv(req["client_secret"], client.SecretEnv) {
		writeJSON(w, 401, map[string]string{"error": "invalid_client"})
		return
	}
	sum := sha256.Sum256([]byte(req["code_verifier"]))
	challenge := base64.RawURLEncoding.EncodeToString(sum[:])
	subject, err := l.redeem(r.Context(), req["code"], req["client_id"], req["redirect_uri"], challenge)
	if err != nil {
		writeJSON(w, 503, map[string]string{"error": "temporarily_unavailable"})
		return
	}
	if subject == "" {
		writeJSON(w, 400, map[string]string{"error": "invalid_grant"})
		return
	}
	writeJSON(w, 200, map[string]any{
		"actor": map[string]string{"issuer": l.config.Issuer, "subject": subject},
		"name":  l.config.Users[subject].Name,
	})
}

func (l *loomLogin) render(w http.ResponseWriter, q url.Values, subject string, status int) {
	// A same-origin POST needs the browser to send Origin. Permit exactly the
	// configured callback as a form redirect destination, keeping scripts off.
	dest := ""
	if q != nil {
		dest = " " + q.Get("redirect_uri")
	}
	w.Header().Set("Referrer-Policy", "same-origin")
	w.Header().Set("Content-Security-Policy", "default-src 'none'; style-src 'unsafe-inline'; frame-ancestors 'none'; base-uri 'none'; form-action 'self'"+dest)
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.WriteHeader(status)
	_ = loginPage.Execute(w, map[string]any{
		"Client": q.Get("client_id"), "Name": l.config.Users[subject].Name,
		"Subject": subject, "Failed": status == http.StatusUnauthorized,
		"Issuer": strings.TrimPrefix(strings.TrimPrefix(l.config.Issuer, "https://"), "http://"),
	})
}
