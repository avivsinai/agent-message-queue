//go:build windows

package route

import (
	"fmt"
	"os"
	"strconv"
	"strings"
	"unsafe"

	"golang.org/x/sys/windows"
)

const treeIdentityPlatform = "windows"

func platformTreeIdentityToken(path string, _ os.FileInfo) (string, error) {
	return "", fmt.Errorf("Windows identity pinning is out of scope")
}

// windowsTreeID is FILE_ID_INFO, which x/sys/windows does not declare.
type windowsTreeID struct {
	volume uint64
	id     [16]byte
}

// platformRelateTrees compares the volume and the file ID of two existing
// directories. Both stay open until both are read, so that neither ID can pass
// to another directory in between.
func platformRelateTrees(a, b string) TreeRelation {
	left, leftErr := openWindowsTree(a)
	if leftErr != nil {
		return TreeRelationUnknown
	}
	defer func() { _ = windows.CloseHandle(left) }()
	right, rightErr := openWindowsTree(b)
	if rightErr != nil {
		return TreeRelationUnknown
	}
	defer func() { _ = windows.CloseHandle(right) }()
	leftID, leftErr := readWindowsTreeID(left)
	rightID, rightErr := readWindowsTreeID(right)
	if leftErr != nil || rightErr != nil {
		return TreeRelationUnknown
	}
	if leftID == rightID {
		return TreeRelationSame
	}
	return TreeRelationDifferent
}

// openWindowsTree opens the directory itself and follows links, as os.Stat
// does. It asks for attributes only and shares everything, so it needs no right
// to list the directory and does not stop another process that renames it.
func openWindowsTree(path string) (windows.Handle, error) {
	name, err := windows.UTF16PtrFromString(path)
	if err != nil {
		return windows.InvalidHandle, err
	}
	return windows.CreateFile(name, windows.FILE_READ_ATTRIBUTES,
		windows.FILE_SHARE_READ|windows.FILE_SHARE_WRITE|windows.FILE_SHARE_DELETE,
		nil, windows.OPEN_EXISTING, windows.FILE_FLAG_BACKUP_SEMANTICS, 0)
}

func readWindowsTreeID(handle windows.Handle) (windowsTreeID, error) {
	var tree windowsTreeID
	if err := windows.GetFileInformationByHandleEx(handle, windows.FileIdInfo,
		(*byte)(unsafe.Pointer(&tree)), uint32(unsafe.Sizeof(tree))); err != nil {
		return windowsTreeID{}, err
	}
	if invalidWindowsIdentity(tree.volume, tree.id) {
		return windowsTreeID{}, fmt.Errorf("the file system reports no usable directory identity")
	}
	return tree, nil
}

// invalidWindowsIdentity reports values that a file system returns when it has
// no identity. They prove nothing about a directory.
func invalidWindowsIdentity(volume uint64, id [16]byte) bool {
	if volume == 0 || volume == ^uint64(0) {
		return true
	}
	var zero, ff [16]byte
	for i := range ff {
		ff[i] = 0xff
	}
	return id == zero || id == ff
}

func validPlatformTreeIdentityToken(token string) bool {
	parts := strings.Split(token, ":")
	if len(parts) != 4 || parts[0] != "v1" || parts[1] != treeIdentityPlatform {
		return false
	}
	volume, err := strconv.ParseUint(parts[2], 16, 64)
	if err != nil || volume == 0 || volume == ^uint64(0) {
		return false
	}
	if len(parts[3]) != 32 {
		return false
	}
	_, err = strconv.ParseUint(parts[3][:16], 16, 64)
	if err != nil {
		return false
	}
	_, err = strconv.ParseUint(parts[3][16:], 16, 64)
	if err != nil {
		return false
	}
	var id, zero, ff [16]byte
	for i := range ff {
		ff[i] = 0xff
	}
	for i := range id {
		v, parseErr := strconv.ParseUint(parts[3][i*2:i*2+2], 16, 8)
		if parseErr != nil {
			return false
		}
		id[i] = byte(v)
	}
	return id != zero && id != ff
}
