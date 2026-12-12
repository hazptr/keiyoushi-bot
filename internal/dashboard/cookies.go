package dashboard

import (
	"errors"
	"fmt"
	"net/http"
	"strings"
	"time"
)

// The dashboard's cookies (ADR 0006 §5), by their name on http; on https they carry the
// __Host- prefix.
const (
	sessionCookie = "kei_session" // the session token
	loginCookie   = "kei_login"   // the sealed login state
)

const hostPrefix = "__Host-"

// cookieName is name as the browser stores it for this base URL.
func (c Config) cookieName(name string) string {
	if c.secure {
		return hostPrefix + name
	}
	return name
}

// cookie builds every cookie the dashboard sets: HttpOnly, Path=/, SameSite=Lax, no Domain;
// with an https base URL Secure and __Host- prefixed. The scheme comes from the configuration,
// never the request: behind a TLS-terminating proxy the server sees plain HTTP. A maxAge of
// zero or less deletes the cookie.
func (c Config) cookie(name, value string, maxAge time.Duration) *http.Cookie {
	ck := &http.Cookie{ //nolint:gosec // Secure follows the base URL's scheme (http only on loopback); checkCookie holds the rule
		Name:     c.cookieName(name),
		Value:    value,
		Path:     "/",
		HttpOnly: true,
		Secure:   c.secure,
		SameSite: http.SameSiteLaxMode,
		MaxAge:   int(maxAge / time.Second),
	}
	if ck.MaxAge <= 0 {
		ck.Value, ck.MaxAge = "", -1
	}
	return ck
}

// checkCookie enforces the rule every cookie the server sets keeps: HttpOnly, Path=/,
// SameSite=Lax, and a __Host- cookie is Secure with no Domain; a Secure one is __Host-.
func checkCookie(ck *http.Cookie) error {
	var errs []error
	if !ck.HttpOnly {
		errs = append(errs, errors.New("not HttpOnly"))
	}
	if ck.Path != "/" {
		errs = append(errs, errors.New("path is not /"))
	}
	if ck.SameSite != http.SameSiteLaxMode {
		errs = append(errs, errors.New("SameSite is not Lax"))
	}
	if ck.Domain != "" {
		errs = append(errs, errors.New("has a Domain"))
	}
	if strings.HasPrefix(ck.Name, hostPrefix) != ck.Secure {
		errs = append(errs, errors.New("__Host- prefix and Secure must go together"))
	}
	if len(errs) > 0 {
		return fmt.Errorf("cookie %q: %w", ck.Name, errors.Join(errs...))
	}
	return nil
}

// setCookie sets ck after checking the rule; a cookie that breaks it is a programming error,
// returned and never sent.
func setCookie(w http.ResponseWriter, ck *http.Cookie) error {
	if err := checkCookie(ck); err != nil {
		return err
	}
	http.SetCookie(w, ck)
	return nil
}
