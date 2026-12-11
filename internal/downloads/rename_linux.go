package downloads

import "runtime"

const exclusiveRenameFlag = 1 // RENAME_NOREPLACE

// syscall does not expose SYS_RENAMEAT2 on every Linux architecture.
func exclusiveRenameTrap() uintptr {
	switch runtime.GOARCH {
	case "386":
		return 353
	case "amd64":
		return 316
	case "arm":
		return 382
	case "arm64", "loong64", "riscv64":
		return 276
	case "mips", "mipsle":
		return 4351
	case "mips64", "mips64le":
		return 5311
	case "ppc64", "ppc64le":
		return 357
	case "s390x":
		return 347
	default:
		return ^uintptr(0) // ENOSYS
	}
}
