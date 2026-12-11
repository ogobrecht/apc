package downloads

const exclusiveRenameFlag = 0x4 // RENAME_EXCL

// renameatx_np is absent from the syscall package.
func exclusiveRenameTrap() uintptr { return 488 }
