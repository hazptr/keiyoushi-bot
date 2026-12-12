package dashboard

import (
	"errors"
	"fmt"
	"net"
	"net/url"
	"path/filepath"
	"strconv"
	"strings"
)

// Defaults of the process configuration (ADR 0006 §10).
const (
	DefaultListen = "127.0.0.1:8080"
	DefaultWebDir = "/web"
)

// Config is the dashboard's process configuration. The zero Config is off.
type Config struct {
	// BaseURL is the public origin, "https://host[:port]" or "http://" on loopback, normalised
	// (lower-case host, no default port, no trailing slash); "" when the dashboard is off. It
	// gives the redirect URI, cookie security, HSTS and the host check.
	BaseURL string
	// Listen is the address the server listens on, host:port.
	Listen string
	// WebDir is the directory with the built SPA, an absolute path.
	WebDir string

	secure bool   // https
	host   string // BaseURL's host[:port], as the Host header must name it
}

// On reports whether the dashboard runs.
func (c Config) On() bool { return c.BaseURL != "" }

// scheme is the base URL's scheme.
func (c Config) scheme() string {
	if c.secure {
		return "https"
	}
	return "http"
}

// ParseConfig validates the dashboard's variables (DASHBOARD_BASE_URL, DASHBOARD_LISTEN,
// DASHBOARD_WEB_DIR): an empty baseURL is off and the others are then ignored; empty listen and
// webDir take the defaults. Every problem is reported, each naming its variable.
func ParseConfig(baseURL, listen, webDir string) (Config, error) {
	if baseURL == "" {
		return Config{}, nil
	}
	c := Config{Listen: listen, WebDir: webDir}
	if c.Listen == "" {
		c.Listen = DefaultListen
	}
	if c.WebDir == "" {
		c.WebDir = DefaultWebDir
	}
	var errs []error
	u, err := parseBaseURL(baseURL)
	if err != nil {
		errs = append(errs, fmt.Errorf("DASHBOARD_BASE_URL %q: %w", baseURL, err))
	} else {
		c.secure = u.Scheme == "https"
		c.host = u.Host
		c.BaseURL = u.Scheme + "://" + u.Host
	}
	if err := checkListen(c.Listen); err != nil {
		errs = append(errs, fmt.Errorf("DASHBOARD_LISTEN %q: %w", c.Listen, err))
	}
	if !filepath.IsAbs(c.WebDir) {
		errs = append(errs, fmt.Errorf("DASHBOARD_WEB_DIR %q: want an absolute path", c.WebDir))
	}
	c.WebDir = filepath.Clean(c.WebDir)
	if len(errs) > 0 {
		return Config{}, errors.Join(errs...)
	}
	return c, nil
}

// parseBaseURL accepts an origin: https with any host, http only on loopback, no user info,
// path (beyond "/"), query or fragment. The host is lower-cased and a default port dropped.
func parseBaseURL(s string) (*url.URL, error) {
	u, err := url.Parse(s)
	if err != nil {
		return nil, fmt.Errorf("not a URL: %w", err)
	}
	if err := checkOrigin(u, s); err != nil {
		return nil, err
	}
	if p := u.Port(); p != "" || strings.HasSuffix(u.Host, ":") {
		n, err := strconv.Atoi(p)
		if err != nil || n < 1 || n > 65535 {
			return nil, fmt.Errorf("port %q out of range", p)
		}
	}
	u.Host = canonicalHost(u.Scheme, u.Host)
	if u.Scheme == "http" && !isLoopback(u.Hostname()) {
		return nil, errors.New("http only on localhost, 127.0.0.1 or [::1]; use https")
	}
	return u, nil
}

// checkOrigin refuses what a base URL may not have beyond scheme, host and port.
func checkOrigin(u *url.URL, raw string) error {
	switch {
	case u.Scheme != "https" && u.Scheme != "http":
		return errors.New("want https://host[:port], or http:// on localhost, 127.0.0.1 or [::1]")
	case u.Opaque != "" || u.Host == "" || u.Hostname() == "":
		return errors.New("no host")
	case u.User != nil:
		return errors.New("user info not allowed")
	case u.Path != "" && u.Path != "/", u.RawPath != "":
		return errors.New("path not allowed; give the origin only")
	case u.RawQuery != "" || u.ForceQuery:
		return errors.New("query not allowed")
	case u.Fragment != "" || strings.Contains(raw, "#"):
		return errors.New("fragment not allowed")
	}
	return nil
}

func isLoopback(host string) bool {
	return host == "localhost" || host == "127.0.0.1" || host == "::1"
}

// canonicalHost lower-cases hostport and drops the scheme's default port, so a Host header and
// the base URL compare equal however the port is written. A host without a port (including a
// bracketed IPv6 address) is kept as it is.
func canonicalHost(scheme, hostport string) string {
	hp := strings.ToLower(hostport)
	host, port, err := net.SplitHostPort(hp)
	if err != nil {
		return hp
	}
	if (scheme == "https" && port == "443") || (scheme == "http" && port == "80") {
		if strings.Contains(host, ":") {
			return "[" + host + "]"
		}
		return host
	}
	return net.JoinHostPort(host, port)
}

func checkListen(addr string) error {
	_, port, err := net.SplitHostPort(addr)
	if err != nil {
		return fmt.Errorf("want host:port: %w", err)
	}
	n, err := strconv.Atoi(port)
	if err != nil || n < 0 || n > 65535 {
		return fmt.Errorf("port %q out of range", port)
	}
	return nil
}
