//go:build !linux && !darwin && !windows

package probe

import (
	"context"

	"github.com/megakuul/galactus/internal/proto"
)

// Other platforms get the portable part of the report only.
func collectPlatform(ctx context.Context, o Options, c *proto.Capabilities) {}

func platformLoad(ctx context.Context, s *Sampler, l *proto.Load) {}

// The portable part of the signature (host name, work directory, tools on
// PATH) is all that is known to matter here.
func platformSignature(h hostFS, add func(key string, values ...string)) {}
