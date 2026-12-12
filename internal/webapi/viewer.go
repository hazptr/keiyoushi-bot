package webapi

import (
	"context"
	"net/http"

	"github.com/disgoorg/snowflake/v2"
)

// Viewer is the signed-in staff member a request is for.
type Viewer struct {
	UserID snowflake.ID
	Name   string
	Admin  bool // the guild owner or a member with Administrator
}

type viewerKey struct{}

// ViewerOf returns the request's viewer; the zero Viewer outside the dashboard's access gate,
// which no API route is.
func ViewerOf(r *http.Request) Viewer {
	v, _ := r.Context().Value(viewerKey{}).(Viewer) // absent: the zero Viewer
	return v
}

// WithViewer returns ctx carrying v: the dashboard sets it once access is granted, and tests
// call handlers with it.
func WithViewer(ctx context.Context, v Viewer) context.Context {
	return context.WithValue(ctx, viewerKey{}, v)
}
