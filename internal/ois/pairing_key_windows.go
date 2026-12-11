package ois

import (
	"os"
	"unsafe"

	"golang.org/x/sys/windows"
)

// Windows ignores the Unix permission bits on os.OpenFile. Install the
// protected DACL during creation, before publishing any secret bytes.
func createPairingKeyFile(path string) (*os.File, error) {
	user, err := windows.GetCurrentProcessToken().GetTokenUser()
	if err != nil {
		return nil, err
	}
	acl, err := windows.SecurityDescriptorFromString("D:P(A;;FA;;;" + user.User.Sid.String() + ")(A;;FA;;;SY)")
	if err != nil {
		return nil, err
	}
	name, err := windows.UTF16PtrFromString(path)
	if err != nil {
		return nil, err
	}
	attr := windows.SecurityAttributes{SecurityDescriptor: acl}
	attr.Length = uint32(unsafe.Sizeof(attr))
	handle, err := windows.CreateFile(name, windows.GENERIC_WRITE, 0, &attr, windows.CREATE_NEW, windows.FILE_ATTRIBUTE_NORMAL, 0)
	if err != nil {
		return nil, err
	}
	return os.NewFile(uintptr(handle), path), nil
}
