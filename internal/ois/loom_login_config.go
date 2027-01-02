package ois

import (
	"fmt"
	"net"
	"net/url"
	"os"
	"regexp"
	"strconv"
	"strings"
)

type LoomLoginConfig struct {
	Issuer  string                     `yaml:"issuer" json:"issuer"`
	Users   map[string]LoomLoginUser   `yaml:"users" json:"users"`
	Clients map[string]LoomLoginClient `yaml:"clients" json:"clients"`

	// Startup-only lookup by digest. Client secrets have no user subject.
	credentials map[string]string
}

type LoomLoginUser struct {
	Name     string `yaml:"name" json:"name"`
	TokenEnv string `yaml:"token_env" json:"token_env"`
}

type LoomLoginClient struct {
	SecretEnv    string   `yaml:"secret_env" json:"secret_env"`
	RedirectURIs []string `yaml:"redirect_uris" json:"redirect_uris"`
}

var (
	loginCredential = regexp.MustCompile(`^[!-~]{32,256}$`)
	loginHost       = regexp.MustCompile(`^[a-z0-9]([a-z0-9.-]*[a-z0-9])?$`)
	loginPath       = regexp.MustCompile(`^/[A-Za-z0-9._~/-]*$`)
)

// Restrict both endpoints to literal origins and simple, already-canonical
// paths. Never normalize a submitted redirect URI to make it match.
func loginURL(raw string, callback bool) bool {
	u, err := url.Parse(raw)
	if err != nil || len(raw) > 2048 || raw != u.Scheme+"://"+u.Host+u.Path {
		return false
	}
	host := u.Hostname()
	ip := net.ParseIP(host)
	if ip == nil && (!loginHost.MatchString(host) || strings.Contains(host, "..")) {
		return false
	}
	if u.Scheme != "https" && !(u.Scheme == "http" && (host == "localhost" || ip.IsLoopback())) {
		return false
	}
	if port := u.Port(); port != "" {
		// Browsers omit default ports from Host and Origin. Never accept an
		// issuer or callback that silently changes at a browser boundary.
		if u.Scheme == "https" && port == "443" || u.Scheme == "http" && port == "80" {
			return false
		}
		n, err := strconv.Atoi(port)
		if err != nil || n < 1 || n > 65535 || port != strconv.Itoa(n) || u.Host != net.JoinHostPort(host, port) {
			return false
		}
	} else if u.Host != host && (ip == nil || u.Host != "["+host+"]") {
		return false
	}
	if !callback {
		return u.Path == ""
	}
	return loginPath.MatchString(u.Path) && !strings.Contains(u.Path, "//") && u.Path == u.JoinPath().Path
}

func (c *LoomLoginConfig) validate(cfg Config) error {
	if !loginURL(c.Issuer, false) || c.Issuer != cfg.Server.PublicURL && c.Issuer != cfg.Server.httpsURL() {
		return fmt.Errorf("loom_login.issuer must match an OIS HTTPS or loopback HTTP public origin")
	}
	if !cfg.Admin.configured() {
		return fmt.Errorf("loom_login requires a dedicated OIS admin credential")
	}
	if len(c.Users) == 0 || len(c.Clients) == 0 {
		return fmt.Errorf("loom_login requires named users and clients")
	}
	c.credentials = make(map[string]string)
	add := func(env, subject string) bool {
		value := os.Getenv(env)
		if !validID(env) || !loginCredential.MatchString(value) || strings.HasPrefix(value, pairedPrefix) || c.reserved(value) {
			return false
		}
		c.credentials[secretDigest(value)] = subject
		return true
	}
	for id, user := range c.Users {
		if !validID(id) || !subjectPart(user.Name) || !add(user.TokenEnv, id) {
			return fmt.Errorf("loom_login.users requires valid subject IDs, names and distinct token_env credentials")
		}
	}
	for id, client := range c.Clients {
		if !validID(id) || len(client.RedirectURIs) == 0 || !add(client.SecretEnv, "") {
			return fmt.Errorf("loom_login.clients requires valid IDs, redirect_uris and distinct secret_env credentials")
		}
		for _, uri := range client.RedirectURIs {
			if !loginURL(uri, true) || strings.HasPrefix(c.Issuer, "https:") && !strings.HasPrefix(uri, "https:") {
				return fmt.Errorf("loom_login.clients requires exact HTTPS redirect URIs with a path (loopback HTTP only for local development)")
			}
		}
	}
	if c.reserved(cfg.Admin.token()) ||
		cfg.ServerEnrollment != nil && c.reserved(os.Getenv(cfg.ServerEnrollment.IssuerEnv)) ||
		cfg.DeviceInvites != nil && (c.reserved(os.Getenv(cfg.DeviceInvites.IssuerEnv)) || c.reserved(os.Getenv(cfg.DeviceInvites.ConsumerEnv))) {
		return fmt.Errorf("loom_login credentials must be independent of administrative and enrollment credentials")
	}
	return nil
}

func (c *LoomLoginConfig) reserved(token string) bool {
	if token == "" {
		return false
	}
	_, ok := c.credentials[secretDigest(token)]
	return ok
}
