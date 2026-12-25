package core

import (
	"context"
	"crypto/sha256"
	"encoding/base32"
	"strings"
)

// MaxRequestKey bounds the key a client gives a request.
const MaxRequestKey = 64

type requestKey struct{}

// WithRequestKey names the request ctx belongs to. A client that does not know
// whether a request arrived, because the connection broke or Galactus was
// restarted, sends it again under the same key, and nothing is done twice.
func WithRequestKey(ctx context.Context, key string) context.Context {
	return context.WithValue(ctx, requestKey{}, key)
}

// RequestID returns the ID that what the request creates has, "" for a request
// without a key. It is the same whenever the user sends the request again; what
// tells apart several things one request creates.
func RequestID(ctx context.Context, what string) string {
	key, _ := ctx.Value(requestKey{}).(string)
	if key == "" {
		return ""
	}
	sum := sha256.Sum256([]byte(Actor(ctx) + "\x00" + what + "\x00" + key))
	return strings.ToLower(base32.HexEncoding.WithPadding(base32.NoPadding).EncodeToString(sum[:]))[:26]
}
