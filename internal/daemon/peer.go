package daemon

import (
	"context"
	"net"
	"net/http"

	"github.com/tokongs/sbx/internal/unixpeer"
)

type peerKey struct{}

// ConnContext records the user on the other end of an API connection, for http.Server's ConnContext. Handlers find
// it with peerUID.
func ConnContext(ctx context.Context, c net.Conn) context.Context {
	uid, ok := unixpeer.UID(c)
	if !ok {
		return ctx
	}

	return context.WithValue(ctx, peerKey{}, uid)
}

// peerUID returns the user who made the request, if the connection it came on says.
func peerUID(r *http.Request) (int, bool) {
	uid, ok := r.Context().Value(peerKey{}).(int)
	return uid, ok
}
