package ois

import (
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/alicebob/miniredis/v2"
	"github.com/wyw-ai/loom-oi/internal/protocol"
)

const (
	testIssuer     = "http://localhost:18680"
	testCallback   = "http://127.0.0.1:18681/callback"
	secondCallback = "http://127.0.0.1:18682/callback"
)

func loginFixture(t *testing.T, issuer string) *fixture {
	loginCredentials(t)
	return newLoginFixture(t, issuer, "", nil)
}

func loginCredentials(t *testing.T) {
	for _, name := range []string{"TEST_ALICE", "TEST_BOB", "TEST_RA", "TEST_DEVOPS"} {
		t.Setenv(name, loginNonce())
	}
}

func newLoginFixture(t *testing.T, issuer, realm string, amend func(*LoomLoginConfig)) *fixture {
	t.Helper()
	return testFixture(t, func(c *Config) {
		if realm != "" {
			c.Core = &CoreConfig{Realm: realm, Endpoint: "ois", DatabaseEnv: "LOGIN_DB", RedisURLEnv: "LOGIN_REDIS"}
		}
		c.Server.AllowedOrigins = []string{"https://other.example"}
		c.Server.PublicURL = issuer
		callback, second := testCallback, secondCallback
		if strings.HasPrefix(issuer, "https:") {
			c.Server.TLSCert, c.Server.TLSKey = "cert", "key"
			callback, second = "https://ra.example/callback", "https://devops.example/callback"
		}
		c.LoomLogin = &LoomLoginConfig{
			Issuer:  issuer,
			Users:   map[string]LoomLoginUser{"alice": {"小林", "TEST_ALICE"}, "bob": {"小林", "TEST_BOB"}},
			Clients: map[string]LoomLoginClient{"ra": {"TEST_RA", []string{callback}}, "devops": {"TEST_DEVOPS", []string{second}}},
		}
		if amend != nil {
			amend(c.LoomLogin)
		}
	})
}

func (f *fixture) loginRequest(method, path, body string, cookie *http.Cookie, change ...func(*http.Request)) *httptest.ResponseRecorder {
	issuer := f.s.cfg.LoomLogin.Issuer
	r := httptest.NewRequest(method, issuer+"/loom-login/"+path, strings.NewReader(body))
	r.RemoteAddr = "127.0.0.1:12345"
	if cookie != nil {
		r.AddCookie(cookie)
	}
	if path == "exchange" {
		r.Header.Set("Content-Type", "application/json")
	} else if method == "POST" {
		r.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		r.Header.Set("Origin", issuer)
	}
	for _, fn := range change {
		fn(r)
	}
	w := httptest.NewRecorder()
	f.s.Handler().ServeHTTP(w, r)
	return w
}

func loginQuery(client, redirect, verifier, state string) string {
	sum := sha256.Sum256([]byte(verifier))
	return "authorize?" + url.Values{
		"client_id": {client}, "redirect_uri": {redirect}, "state": {state},
		"code_challenge_method": {"S256"}, "code_challenge": {base64.RawURLEncoding.EncodeToString(sum[:])},
	}.Encode()
}

func loginRedirect(t *testing.T, w *httptest.ResponseRecorder, redirect, state string) string {
	t.Helper()
	loc, err := url.Parse(w.Header().Get("Location"))
	if err != nil || w.Code != 303 || !strings.HasPrefix(loc.String(), redirect+"?") || loc.Query().Get("state") != state || len(loc.Query()) != 2 || !loginState.MatchString(loc.Query().Get("code")) {
		t.Fatalf("unexpected redirect %v %d %v", err, w.Code, loc)
	}
	return loc.Query().Get("code")
}

func (f *fixture) redeem(client, credential, redirect, code, verifier string) *httptest.ResponseRecorder {
	body, _ := json.Marshal(map[string]string{
		"client_id": client, "client_secret": os.Getenv(credential), "redirect_uri": redirect,
		"code": code, "code_verifier": verifier,
	})
	return f.loginRequest("POST", "exchange", string(body), nil)
}

func TestLoomLoginSSO(t *testing.T) {
	base := testFixture(t, nil)
	base.must("GET", "/loom-login/", "", nil, 404)
	base.must("POST", "/loom-login/exchange", "", nil, 404)
	f := loginFixture(t, testIssuer)
	verifier, state := loginNonce(), loginNonce()
	path := loginQuery("ra", testCallback, verifier, state)
	page := f.loginRequest("GET", path, "", nil)
	if page.Code != 200 || page.Header().Get("Cache-Control") != "no-store" || !strings.Contains(page.Body.String(), `name="token"`) || page.Header().Get("Content-Security-Policy") == "" {
		t.Fatal("login form missing")
	}
	for _, cred := range []string{"TEST_ALICE", "TEST_BOB", "TEST_RA", "TEST_DEVOPS"} {
		f.must("GET", "/api/v1/channels", os.Getenv(cred), nil, 403)
		config, _ := json.Marshal(f.s.Config())
		if strings.Contains(string(config), os.Getenv(cred)) || strings.Contains(page.Body.String(), os.Getenv(cred)) {
			t.Fatal("credential disclosed")
		}
	}
	for _, user := range []string{"alice", "bob"} {
		resp := f.loginRequest("POST", path, "token="+os.Getenv("TEST_"+strings.ToUpper(user)), nil)
		code := loginRedirect(t, resp, testCallback, state)
		cookie := resp.Result().Cookies()[0]
		if !cookie.HttpOnly || cookie.Secure || cookie.SameSite != http.SameSiteLaxMode || cookie.Domain != "" || cookie.MaxAge != 28800 {
			t.Fatal("bad loopback cookie")
		}
		profile := f.loginRequest("GET", "", "", cookie)
		if profile.Code != 200 || !strings.Contains(profile.Body.String(), user) {
			t.Fatal("wrong profile")
		}
		wanted := `{"actor":{"issuer":"http://localhost:18680","subject":"` + user + `"},"name":"小林"}`
		result := f.redeem("ra", "TEST_RA", testCallback, code, verifier)
		if result.Code != 200 || strings.TrimSpace(result.Body.String()) != wanted {
			t.Fatalf("wrong identity %d %s", result.Code, result.Body.String())
		}
		otherState := loginNonce()
		other := f.loginRequest("GET", loginQuery("devops", secondCallback, verifier, otherState), "", cookie)
		code = loginRedirect(t, other, secondCallback, otherState)
		result = f.redeem("devops", "TEST_DEVOPS", secondCallback, code, verifier)
		if result.Code != 200 || strings.TrimSpace(result.Body.String()) != wanted {
			t.Fatal("second app did not receive the same identity")
		}
	}
}

func TestLoomLoginOneTimeAndExpiry(t *testing.T) {
	f := loginFixture(t, testIssuer)
	now := time.Now()
	f.s.login.now = func() time.Time { return now }
	verifier, state := loginNonce(), loginNonce()
	path := loginQuery("ra", testCallback, verifier, state)
	login := func() *http.Cookie {
		return f.loginRequest("POST", "", "token="+os.Getenv("TEST_ALICE"), nil).Result().Cookies()[0]
	}
	cookie := login()
	issue := func() string { return loginRedirect(t, f.loginRequest("GET", path, "", cookie), testCallback, state) }
	redeem := func(code string) int { return f.redeem("ra", "TEST_RA", testCallback, code, verifier).Code }
	code := issue()
	if f.redeem("ra", "TEST_DEVOPS", testCallback, code, verifier).Code != 401 ||
		f.redeem("devops", "TEST_DEVOPS", secondCallback, code, verifier).Code != 400 ||
		f.redeem("ra", "TEST_RA", secondCallback, code, verifier).Code != 400 ||
		f.redeem("ra", "TEST_RA", testCallback, issue(), loginNonce()).Code != 400 {
		t.Fatal("bad binding accepted")
	}
	code = issue()
	results := make(chan int, 10)
	for range 10 {
		go func() { results <- redeem(code) }()
	}
	wins := 0
	for range 10 {
		if <-results == 200 {
			wins++
		}
	}
	if wins != 1 || redeem(code) != 400 {
		t.Fatal("authorization code not single-use")
	}
	code = issue()
	now = now.Add(codeLifetime)
	if redeem(code) != 400 {
		t.Fatal("accepted expired code")
	}
	code = issue()
	out := f.loginRequest("POST", "logout", "", cookie)
	if out.Code != 303 || out.Result().Cookies()[0].MaxAge != -1 || redeem(code) != 400 || f.loginRequest("GET", path, "", cookie).Code != 200 {
		t.Fatal("logout did not revoke outstanding credentials")
	}
	cookie = login()
	now = now.Add(loginLifetime - time.Second)
	code = issue()
	now = now.Add(time.Second)
	if redeem(code) != 400 || f.loginRequest("GET", path, "", cookie).Code != 200 {
		t.Fatal("expired session accepted")
	}
}

func TestLoomLoginSessionIsolation(t *testing.T) {
	f := loginFixture(t, testIssuer)
	verifier, state := loginNonce(), loginNonce()
	path := loginQuery("ra", testCallback, verifier, state)
	login := f.loginRequest("POST", path, "token="+os.Getenv("TEST_ALICE"), nil)
	code := loginRedirect(t, login, testCallback, state)
	cookie := login.Result().Cookies()[0]
	request := httptest.NewRequest("GET", testIssuer+"/api/v1/channels", nil)
	request.AddCookie(cookie)
	w := httptest.NewRecorder()
	f.s.Handler().ServeHTTP(w, request)
	if w.Code != 401 {
		t.Fatal("a browser login authorized OIS management")
	}
	// A second login rotates the previous session, including pending codes.
	switched := f.loginRequest("POST", path, "token="+os.Getenv("TEST_BOB"), cookie)
	if f.redeem("ra", "TEST_RA", testCallback, code, verifier).Code != 400 ||
		f.loginRequest("GET", path, "", cookie).Code != 200 {
		t.Fatal("previous user's session survived account change")
	}
	code = loginRedirect(t, switched, testCallback, state)
	cookie = switched.Result().Cookies()[0]
	server, err := New(f.config)
	if err != nil {
		t.Fatal(err)
	}
	defer server.Close()
	restarted := &fixture{s: server}
	if restarted.redeem("ra", "TEST_RA", testCallback, code, verifier).Code != 400 ||
		restarted.loginRequest("GET", path, "", cookie).Code != 200 {
		t.Fatal("session or code shared without a Core store")
	}
}

func TestLoomLoginRequestBoundary(t *testing.T) {
	f := loginFixture(t, testIssuer)
	state, verifier := loginNonce(), loginNonce()
	path := loginQuery("ra", testCallback, verifier, state)
	body := "token=" + os.Getenv("TEST_ALICE")
	for _, wrong := range []string{path + "&client_id=ra", path + "&next=evil", loginQuery("ra", secondCallback, verifier, state),
		loginQuery("ra", testCallback+"/x", verifier, state), loginQuery("unknown", testCallback, verifier, state),
		strings.Replace(path, "S256", "plain", 1), strings.Replace(path, state, "abc", 1), strings.Replace(path, "code_challenge=", "code_challenge=+", 1)} {
		r := f.loginRequest("POST", wrong, body, nil)
		if r.Code != 400 || r.Header().Get("Location") != "" || len(r.Result().Cookies()) != 0 {
			t.Fatalf("unexpected response %d for %s", r.Code, wrong)
		}
	}
	for _, change := range []func(*http.Request){
		func(r *http.Request) { r.Header.Del("Origin") },
		func(r *http.Request) { r.Header.Set("Origin", "https://other.example") },
		func(r *http.Request) { r.Header.Set("Sec-Fetch-Site", "cross-site") },
		func(r *http.Request) { r.Host = "other.example" },
		func(r *http.Request) { r.RemoteAddr = "192.0.2.4:80"; r.Header.Set("X-Forwarded-Proto", "https") },
	} {
		if f.loginRequest("POST", path, body, nil, change).Code != 403 || f.loginRequest("POST", "logout", "", nil, change).Code != 403 {
			t.Fatal("insecure request accepted")
		}
	}
	for _, invalid := range []string{"token=" + os.Getenv("TEST_RA"), "token=unknown", body + "&token=other", body + "&subject=bob"} {
		if r := f.loginRequest("POST", path, invalid, nil); r.Code != 401 || strings.Contains(r.Body.String(), os.Getenv("TEST_ALICE")) {
			t.Fatal("invalid login accepted or token reflected")
		}
	}
	if f.loginRequest("POST", "exchange", "{}", nil, func(r *http.Request) { r.Header.Set("Origin", testIssuer) }).Code != 403 {
		t.Fatal("browser exchange accepted")
	}
	secure := loginFixture(t, "https://login.example")
	cookie := secure.loginRequest("POST", "", "token="+os.Getenv("TEST_ALICE"), nil).Result().Cookies()[0]
	if !cookie.Secure || cookie.Path != "/" || !strings.HasPrefix(cookie.Name, "__Host-") {
		t.Fatal("expected secure host-only HTTPS cookie")
	}
	if secure.loginRequest("GET", "", "", nil, func(r *http.Request) { r.TLS = nil }).Code != 403 {
		t.Fatal("cleartext accepted by HTTPS issuer")
	}
}

func TestLoomLoginConfig(t *testing.T) {
	f := loginFixture(t, testIssuer)
	for _, env := range []string{"", "TEST_ALICE", "TEST_RA"} {
		cfg := f.s.Config()
		cfg.Admin.TokenEnv = env
		if err := cfg.LoomLogin.validate(cfg); err == nil {
			t.Fatal("anonymous or shared OIS administrator credential accepted")
		}
	}
	for _, origin := range []string{"http://localhost:80", "https://login.example:443"} {
		cfg := f.s.Config()
		cfg.Server.PublicURL = origin
		cfg.LoomLogin.Issuer = origin
		if err := cfg.LoomLogin.validate(cfg); err == nil {
			t.Fatalf("issuer with an explicit default port accepted: %s", origin)
		}
		cfg = f.s.Config()
		client := cfg.LoomLogin.Clients["ra"]
		client.RedirectURIs = []string{origin + "/callback"}
		cfg.LoomLogin.Clients["ra"] = client
		if err := cfg.LoomLogin.validate(cfg); err == nil {
			t.Fatalf("callback with an explicit default port accepted: %s", origin)
		}
	}
	for _, uri := range []string{"http://evil.example/cb", "https://*.example/cb", "https://user@example.com/cb", "https://example.com/cb?",
		"https://example.com/cb#", "https://example.com/cb/..", "https://example.com//host", "https://example.com/%2Fcb",
		"https://example.com:65536/cb", "https://example.com/cb?code=x", "https://example.com/cb#x", "//host/path"} {
		if loginURL(uri, true) {
			t.Fatalf("accepted unsafe redirect %s", uri)
		}
	}
	for _, value := range []string{"", "short", os.Getenv("TEST_RA"), os.Getenv("TEST_BOB")} {
		t.Setenv("TEST_ALICE", value)
		if _, err := ReadConfig(f.config); err == nil {
			t.Fatal("missing, weak or shared credentials allowed")
		}
	}
}

func loginRealm(t *testing.T) string {
	t.Helper()
	loginCredentials(t)
	t.Setenv("LOGIN_REDIS", "redis://"+miniredis.RunT(t).Addr())
	t.Setenv("LOGIN_DB", replicaDatabase(t))
	return protocol.ID("login_")
}

func TestLoomLoginReplicas(t *testing.T) {
	realm := loginRealm(t)
	first := newLoginFixture(t, testIssuer, realm, nil)
	second := newLoginFixture(t, testIssuer, realm, nil)
	if first.s.login.db == second.s.login.db {
		t.Fatal("shared connection pool")
	}
	state, verifier := loginNonce(), loginNonce()
	path := loginQuery("ra", testCallback, verifier, state)
	login := first.loginRequest("POST", path, "token="+os.Getenv("TEST_ALICE"), nil)
	code := loginRedirect(t, login, testCallback, state)
	cookie := login.Result().Cookies()[0]

	// The same credentials on a different endpoint/issuer grant no access.
	for _, other := range []*fixture{
		newLoginFixture(t, testIssuer, protocol.ID("other_"), nil),
		newLoginFixture(t, "http://localhost:19598", realm, nil),
	} {
		if other.loginRequest("GET", path, "", cookie).Code != 200 || other.redeem("ra", "TEST_RA", testCallback, code, verifier).Code != 400 {
			t.Fatal("login crossed issuer or deployment boundary")
		}
	}
	if resp := second.redeem("ra", "TEST_RA", testCallback, code, verifier); resp.Code != 200 || !strings.Contains(resp.Body.String(), `"subject":"alice"`) {
		t.Fatalf("cross-replica exchange failed: %d %s", resp.Code, resp.Body.String())
	}

	code = loginRedirect(t, second.loginRequest("GET", loginQuery("devops", secondCallback, verifier, state), "", cookie), secondCallback, state)
	// Redeemers arrive through two real, independent OIS database pools.
	const n = 12
	results := make(chan int, n)
	for i := range n {
		replica := []*fixture{first, second}[i%2]
		go func() { results <- replica.redeem("devops", "TEST_DEVOPS", secondCallback, code, verifier).Code }()
	}
	wins := 0
	for range n {
		switch status := <-results; status {
		case 200:
			wins++
		case 400:
		default:
			t.Errorf("unexpected exchange response %d", status)
		}
	}
	if wins != 1 {
		t.Fatalf("got %d successful exchanges, want 1", wins)
	}

	code = loginRedirect(t, first.loginRequest("GET", path, "", cookie), testCallback, state)
	if err := first.s.Close(); err != nil {
		t.Fatal(err)
	}
	replacement := newLoginFixture(t, testIssuer, realm, nil)
	if replacement.redeem("ra", "TEST_RA", testCallback, code, verifier).Code != 200 {
		t.Fatal("rolling restart lost pending grant")
	}
	code = loginRedirect(t, replacement.loginRequest("GET", path, "", cookie), testCallback, state)
	if second.loginRequest("POST", "logout", "", cookie).Code != 303 || replacement.redeem("ra", "TEST_RA", testCallback, code, verifier).Code != 400 || replacement.loginRequest("GET", path, "", cookie).Code != 200 {
		t.Fatal("logout failed to revoke session and pending grant on all replicas")
	}
}

func TestLoomLoginReplicaRotation(t *testing.T) {
	realm := loginRealm(t)
	first := newLoginFixture(t, testIssuer, realm, nil)
	pathState, verifier := loginNonce(), loginNonce()
	path := loginQuery("ra", testCallback, verifier, pathState)
	login := first.loginRequest("POST", path, "token="+os.Getenv("TEST_ALICE"), nil)
	code := loginRedirect(t, login, testCallback, pathState)
	cookie := login.Result().Cookies()[0]
	issue := func() string {
		return loginRedirect(t, first.loginRequest("GET", path, "", cookie), testCallback, pathState)
	}

	t.Setenv("NEW_CLIENT", loginNonce())
	t.Setenv("NEW_USER", loginNonce())
	changed := newLoginFixture(t, testIssuer, realm, func(c *LoomLoginConfig) {
		c.Clients["ra"] = LoomLoginClient{"NEW_CLIENT", []string{testCallback}}
	})
	if changed.redeem("ra", "NEW_CLIENT", testCallback, code, verifier).Code != 400 {
		t.Fatal("rotated client redeemed a previous grant")
	}
	callback := newLoginFixture(t, testIssuer, realm, func(c *LoomLoginConfig) {
		c.Clients["ra"] = LoomLoginClient{"TEST_RA", []string{secondCallback}}
	})
	if callback.redeem("ra", "TEST_RA", testCallback, issue(), verifier).Code != 400 {
		t.Fatal("removed callback redeemed a previous grant")
	}
	code = issue()
	rotated := newLoginFixture(t, testIssuer, realm, func(c *LoomLoginConfig) {
		c.Users["alice"] = LoomLoginUser{"小林", "NEW_USER"}
	})
	if rotated.redeem("ra", "TEST_RA", testCallback, code, verifier).Code != 400 || first.loginRequest("GET", path, "", cookie).Code != 200 {
		t.Fatal("rotated credential left an active session")
	}
	login = first.loginRequest("POST", path, "token="+os.Getenv("TEST_BOB"), nil)
	code = loginRedirect(t, login, testCallback, pathState)
	cookie = login.Result().Cookies()[0]
	removed := newLoginFixture(t, testIssuer, realm, func(c *LoomLoginConfig) { delete(c.Users, "bob") })
	if removed.loginRequest("GET", path, "", cookie).Code != 200 || first.redeem("ra", "TEST_RA", testCallback, code, verifier).Code != 400 {
		t.Fatal("removed subject retained a session")
	}
}

func TestLoomLoginReplicaUnavailable(t *testing.T) {
	realm := loginRealm(t)
	first := newLoginFixture(t, testIssuer, realm, nil)
	second := newLoginFixture(t, testIssuer, realm, nil)
	state, verifier := loginNonce(), loginNonce()
	path := loginQuery("ra", testCallback, verifier, state)
	token := "token=" + os.Getenv("TEST_ALICE")
	login := first.loginRequest("POST", path, token, nil)
	code := loginRedirect(t, login, testCallback, state)
	cookie := login.Result().Cookies()[0]
	// Only the temporary schema created by replicaDatabase is in scope.
	exec := func(q string, args ...any) {
		t.Helper()
		if _, err := first.s.login.db.Exec(q, args...); err != nil {
			t.Fatal(err)
		}
	}
	exec("ALTER TABLE loom_ois_login_sessions RENAME TO unavailable")
	for _, result := range []*httptest.ResponseRecorder{
		second.loginRequest("POST", path, token, nil),
		second.loginRequest("POST", "logout", "", cookie),
		second.redeem("ra", "TEST_RA", testCallback, code, verifier),
	} {
		if result.Code != 503 || len(result.Result().Cookies()) != 0 || result.Header().Get("Location") != "" {
			t.Fatal("failed storage operation issued or cleared credentials")
		}
	}
	exec("ALTER TABLE unavailable RENAME TO loom_ois_login_sessions")
	if first.redeem("ra", "TEST_RA", testCallback, code, verifier).Code != 200 {
		t.Fatal("storage error consumed grant")
	}
	issue := func() string {
		return loginRedirect(t, first.loginRequest("GET", path, "", cookie), testCallback, state)
	}
	code = issue()
	exec("UPDATE loom_ois_login_codes SET expires=0 WHERE id=$1", secretDigest(code))
	if second.redeem("ra", "TEST_RA", testCallback, code, verifier).Code != 400 {
		t.Fatal("accepted expired code")
	}
	code = issue()
	exec("UPDATE loom_ois_login_sessions SET expires=0 WHERE sid=$1", secretDigest(cookie.Value))
	if second.redeem("ra", "TEST_RA", testCallback, code, verifier).Code != 400 || first.loginRequest("GET", path, "", cookie).Code != 200 {
		t.Fatal("accepted expired session")
	}
}
