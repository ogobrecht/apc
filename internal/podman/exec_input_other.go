//go:build !linux && !darwin

package podman

import (
	"context"
	"io"
)

func execInput(_ context.Context, input io.Reader) (io.Reader, bool) {
	return input, false
}
