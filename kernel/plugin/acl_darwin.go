package plugin

import (
	"encoding/binary"
	"fmt"
	"syscall"
	"unsafe"
)

// aclGrants returns an error when an entry of the access control list of
// the file at p, a what, which its mode does not show, allows anything to
// anyone: macOS grants by such an entry what the mode refuses, such as
// writing a file of root. An entry that denies takes nothing away from
// what the mode says, so it is let be.
func aclGrants(p, what string) error {
	n, err := aclPermits(p)
	if err != nil {
		return fmt.Errorf("the %s %s: read its access control list: %w", what, p, err)
	}
	if n > 0 {
		return fmt.Errorf("the %s %s has an access control list that allows more than its mode shows", what, p)
	}
	return nil
}

// attrList is the struct attrlist of getattrlist.
type attrList struct {
	bitmapCount uint16
	_           uint16
	commonAttr  uint32
	volAttr     uint32
	dirAttr     uint32
	fileAttr    uint32
	forkAttr    uint32
}

const (
	attrCmnExtendedSecurity = 0x00400000
	attrCmnReturnedAttrs    = 0x80000000
	fsoptNoFollow           = 0x1
	// kauthFilesecMagic opens a struct kauth_filesec.
	kauthFilesecMagic = 0x012cc16d
	// kauthFilesecNoACL as the count of entries says there is no list.
	kauthFilesecNoACL = 0xffffffff
	kauthACEKindMask  = 0xf
	kauthACEPermit    = 1
	// The sizes of the parts of a struct kauth_filesec.
	filesecHeader = 4 + 16 + 16 + 4 + 4
	aceSize       = 16 + 4 + 4
)

// aclPermits returns how many entries of the access control list of p, not
// followed when it is a symbolic link, allow something.
func aclPermits(p string) (int, error) {
	path, err := syscall.BytePtrFromString(p)
	if err != nil {
		return 0, err
	}
	al := attrList{bitmapCount: 5, commonAttr: attrCmnReturnedAttrs | attrCmnExtendedSecurity}
	buf := make([]byte, 64<<10)
	// The pointers are made in the call, so the objects stay where they
	// are until it returns.
	_, _, errno := syscall.Syscall6(syscall.SYS_GETATTRLIST, uintptr(unsafe.Pointer(path)), uintptr(unsafe.Pointer(&al)), uintptr(unsafe.Pointer(&buf[0])), uintptr(len(buf)), fsoptNoFollow, 0) //nolint:gosec // getattrlist has no wrapper in syscall
	if errno != 0 {
		return 0, errno
	}
	return parseFilesec(buf)
}

// parseFilesec reads what getattrlist wrote to buf: its length, the
// attributes it returned, and, when the extended security is one, a
// reference to a struct kauth_filesec.
func parseFilesec(buf []byte) (int, error) {
	le := binary.LittleEndian
	const ref = 4 + 20
	if len(buf) < ref || int(le.Uint32(buf)) > len(buf) {
		return 0, fmt.Errorf("getattrlist gave %d bytes", len(buf))
	}
	buf = buf[:le.Uint32(buf)]
	if le.Uint32(buf[4:])&attrCmnExtendedSecurity == 0 {
		return 0, nil
	}
	if len(buf) < ref+8 {
		return 0, fmt.Errorf("getattrlist gave no reference to the extended security")
	}
	// The offset is signed, from the reference itself; a negative one
	// reads as too large.
	off, size := int64(le.Uint32(buf[ref:])), int64(le.Uint32(buf[ref+4:]))
	start := ref + off
	if size == 0 {
		return 0, nil
	}
	if start+size > int64(len(buf)) || size < filesecHeader {
		return 0, fmt.Errorf("getattrlist gave an extended security out of bounds")
	}
	sec := buf[start : start+size]
	if le.Uint32(sec) != kauthFilesecMagic {
		return 0, fmt.Errorf("the extended security has no known magic")
	}
	count := le.Uint32(sec[filesecHeader-8:])
	if count == kauthFilesecNoACL {
		return 0, nil
	}
	if int64(count) > (size-filesecHeader)/aceSize {
		return 0, fmt.Errorf("the access control list claims %d entries", count)
	}
	permits := 0
	for i := range int(count) {
		ace := sec[filesecHeader+i*aceSize:]
		if le.Uint32(ace[16:])&kauthACEKindMask == kauthACEPermit {
			permits++
		}
	}
	return permits, nil
}
