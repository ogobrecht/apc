//go:build !linux && !darwin && !windows

package certs

import (
	"fmt"
	"runtime"
)

func (i *trustInstaller) install() {
	i.result("Trust store", "", fmt.Errorf("trust installation is unavailable on %s", runtime.GOOS))
}
