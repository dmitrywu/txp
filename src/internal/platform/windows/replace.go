//go:build windows

package windows

import (
	"syscall"
	"unsafe"

	"golang.org/x/sys/windows"
)

var (
	kernel32        = windows.NewLazySystemDLL("kernel32.dll")
	procReplaceFile = kernel32.NewProc("ReplaceFileW")
	procMoveFileEx  = kernel32.NewProc("MoveFileExW")
)

const (
	replacefileWriteThrough     = 0x00000001
	replacefileIgnoreMergeError = 0x00000002
)

// WinFileReplacer implements config.FileReplacer using Win32 ReplaceFileW
// so the actually displaced target file is preserved in backupPath.
type WinFileReplacer struct{}

func (WinFileReplacer) ReplaceFile(targetPath, tempPath, backupPath string) error {
	targetPtr, err := syscall.UTF16PtrFromString(targetPath)
	if err != nil {
		return err
	}
	tempPtr, err := syscall.UTF16PtrFromString(tempPath)
	if err != nil {
		return err
	}
	var backupPtr *uint16
	if backupPath != "" {
		backupPtr, err = syscall.UTF16PtrFromString(backupPath)
		if err != nil {
			return err
		}
	}
	ret, _, callErr := procReplaceFile.Call(
		uintptr(unsafe.Pointer(targetPtr)),
		uintptr(unsafe.Pointer(tempPtr)),
		uintptr(unsafe.Pointer(backupPtr)),
		replacefileWriteThrough|replacefileIgnoreMergeError,
		0,
		0,
	)
	if ret == 0 {
		if callErr != nil && callErr != syscall.Errno(0) {
			return callErr
		}
		return syscall.EINVAL
	}
	return nil
}

// CreateFile implements config.FileCreator without overwriting a target that
// appeared after the absence check. The temporary file is in the same directory,
// so MoveFileExW performs a same-volume publication on FAT as well as NTFS.
func (WinFileReplacer) CreateFile(targetPath, tempPath string) error {
	targetPtr, err := syscall.UTF16PtrFromString(targetPath)
	if err != nil {
		return err
	}
	tempPtr, err := syscall.UTF16PtrFromString(tempPath)
	if err != nil {
		return err
	}
	const moveFileWriteThrough = 0x00000008
	// Deliberately omit MOVEFILE_REPLACE_EXISTING and MOVEFILE_COPY_ALLOWED.
	ret, _, callErr := procMoveFileEx.Call(uintptr(unsafe.Pointer(tempPtr)), uintptr(unsafe.Pointer(targetPtr)), moveFileWriteThrough)
	if ret == 0 {
		if callErr != nil && callErr != syscall.Errno(0) {
			return callErr
		}
		return syscall.EINVAL
	}
	return nil
}
