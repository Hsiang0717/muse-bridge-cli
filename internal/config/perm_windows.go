//go:build windows

package config

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"golang.org/x/sys/windows"
)

// ProtectControlDir applies a protected DACL granting full control only to the
// current user SID and Local SYSTEM.
func ProtectControlDir(dir string) error {
	return protectWindowsACL(dir, true)
}

// ProtectControlFile applies a protected DACL granting full control only to the
// current user SID and Local SYSTEM.
func ProtectControlFile(path string) error {
	return protectWindowsACL(path, false)
}

func protectWindowsACL(path string, isDir bool) error {
	user, err := windows.GetCurrentProcessToken().GetTokenUser()
	if err != nil {
		return err
	}
	sysSID, err := windows.CreateWellKnownSid(windows.WinLocalSystemSid)
	if err != nil {
		return err
	}
	inherit := windows.NO_INHERITANCE
	if isDir {
		inherit = windows.SUB_CONTAINERS_AND_OBJECTS_INHERIT
	}
	entries := []windows.EXPLICIT_ACCESS{
		{
			AccessPermissions: windows.GENERIC_ALL,
			AccessMode:        windows.GRANT_ACCESS,
			Inheritance:       uint32(inherit),
			Trustee: windows.TRUSTEE{
				TrusteeForm:  windows.TRUSTEE_IS_SID,
				TrusteeType:  windows.TRUSTEE_IS_USER,
				TrusteeValue: windows.TrusteeValueFromSID(user.User.Sid),
			},
		},
		{
			AccessPermissions: windows.GENERIC_ALL,
			AccessMode:        windows.GRANT_ACCESS,
			Inheritance:       uint32(inherit),
			Trustee: windows.TRUSTEE{
				TrusteeForm:  windows.TRUSTEE_IS_SID,
				TrusteeType:  windows.TRUSTEE_IS_WELL_KNOWN_GROUP,
				TrusteeValue: windows.TrusteeValueFromSID(sysSID),
			},
		},
	}
	acl, err := windows.ACLFromEntries(entries, nil)
	if err != nil {
		return err
	}
	return windows.SetNamedSecurityInfo(
		path,
		windows.SE_FILE_OBJECT,
		windows.DACL_SECURITY_INFORMATION|windows.PROTECTED_DACL_SECURITY_INFORMATION,
		nil,
		nil,
		acl,
		nil,
	)
}

// OpenFileNoFollow opens path after verifying via Lstat and Win32 attributes
// that it is not a symlink or NTFS reparse point (e.g. directory junction).
func OpenFileNoFollow(path string, flag int, perm os.FileMode) (*os.File, error) {
	if info, err := os.Lstat(path); err == nil {
		if info.Mode()&os.ModeSymlink != 0 || isWindowsReparsePoint(path) {
			return nil, fmt.Errorf("refusing to follow symlink or reparse point: %s", path)
		}
	}
	return os.OpenFile(path, flag, perm)
}

// CheckHardlinkCount returns 1 on Windows (hardlink count inspection not available
// through standard stat fields).
func CheckHardlinkCount(path string) (uint64, error) {
	return 1, nil
}

// WarnIfSharedMuseHome returns a warning string if dir sits under a shared location.
func WarnIfSharedMuseHome(dir string) string {
	norm := strings.ToLower(filepath.Clean(dir))
	for _, prefix := range []string{`c:\users\public`, `c:\programdata`, `c:\windows\temp`} {
		if norm == prefix || strings.HasPrefix(norm, prefix+`\`) {
			return fmt.Sprintf("MUSE_HOME (%s) is inside a shared Windows directory; move it to your user profile", dir)
		}
	}
	return ""
}
