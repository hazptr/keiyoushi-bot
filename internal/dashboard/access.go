package dashboard

import (
	"net/http"

	"github.com/hazptr/kei-kun/internal/webapi"
)

// gate decides whether a request may reach an /api route of kind k: the viewer it is for, or
// the refusal to answer with. Every /api route is behind it.
type gate func(r *http.Request, k webapi.Kind) (webapi.Viewer, *webapi.Error)

// signedOut is the gate until sign-in exists: no request has a session, so every /api route
// answers 401.
func signedOut(*http.Request, webapi.Kind) (webapi.Viewer, *webapi.Error) {
	return webapi.Viewer{}, &webapi.Error{
		Status: http.StatusUnauthorized, Code: webapi.CodeUnauthenticated, Msg: "Not signed in.",
	}
}
