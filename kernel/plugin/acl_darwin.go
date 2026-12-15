package plugin

import (
	"encoding/binary"
	"errors"
	"fmt"
	"syscall"
	"unsafe"
)

// aclGrants returns an error when the access control list of p, which its
// mode does not show, may allow anything to anyone: macOS grants by such
// an entry what the mode refuses, such as writing a file of root. An entry
// that denies takes nothing away from what the mode says, so it is let be.
// A list that cannot be read counts as one that allows.
func aclGrants(p string) error {
	if err := aclPermits(p); err != nil {
		return fmt.Errorf("%s has an access control list that may allow more than its mode shows: %w", p, err)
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
	// What getattrlist writes before the reference to the extended
	// security: its length and the attributes it returned.
	refAt = 4 + 20
	// The sizes of the reference and of the parts of a struct
	// kauth_filesec.
	refSize       = 4 + 4
	filesecHeader = 4 + 16 + 16 + 4 + 4
	aceSize       = 16 + 4 + 4
)

// errPermits says that an entry of the list allows something.
var errPermits = errors.New("an entry allows")

// aclPermits returns an error unless the access control list of p, not
// followed when it is a symbolic link, has no entry that allows.
func aclPermits(p string) error {
	path, err := syscall.BytePtrFromString(p)
	if err != nil {
		return err
	}
	al := attrList{bitmapCount: 5, commonAttr: attrCmnReturnedAttrs | attrCmnExtendedSecurity}
	buf := make([]byte, 64<<10)
	// The pointers are made in the call, so the objects stay where they
	// are until it returns.
	_, _, errno := syscall.Syscall6(syscall.SYS_GETATTRLIST, uintptr(unsafe.Pointer(path)), uintptr(unsafe.Pointer(&al)), uintptr(unsafe.Pointer(&buf[0])), uintptr(len(buf)), fsoptNoFollow, 0) //nolint:gosec // getattrlist has no wrapper in syscall
	if errno != 0 {
		return fmt.Errorf("getattrlist: %w", errno)
	}
	return parseFilesec(buf)
}

// parseFilesec reads what getattrlist wrote to buf: its length, the
// attributes it returned, and, when the extended security is one, a
// reference to a struct kauth_filesec. It returns nil when no entry
// allows, and an error when one does or when what it reads makes no sense,
// so that a list it cannot read counts as one that allows.
func parseFilesec(buf []byte) error {
	le := binary.LittleEndian
	if len(buf) < 4 {
		return fmt.Errorf("getattrlist gave %d bytes", len(buf))
	}
	n := le.Uint32(buf)
	if n < refAt || uint64(n) > uint64(len(buf)) {
		return fmt.Errorf("getattrlist says it gave %d bytes of %d", n, len(buf))
	}
	buf = buf[:n]
	if le.Uint32(buf[4:])&attrCmnExtendedSecurity == 0 {
		return nil
	}
	if len(buf) < refAt+refSize {
		return errors.New("getattrlist gave no reference to the extended security")
	}
	// The offset is signed, from the reference itself.
	off, size := int64(int32(le.Uint32(buf[refAt:]))), int64(le.Uint32(buf[refAt+4:])) //nolint:gosec // the offset is an int32 as the system writes it
	if size == 0 {
		return nil
	}
	start := refAt + off
	if start < refAt+refSize || size < filesecHeader || start+size > int64(len(buf)) {
		return fmt.Errorf("getattrlist gave an extended security of %d bytes at %d, out of its %d", size, start, len(buf))
	}
	sec := buf[start : start+size]
	if le.Uint32(sec) != kauthFilesecMagic {
		return errors.New("the extended security has no known magic")
	}
	count := le.Uint32(sec[filesecHeader-8:])
	if count == kauthFilesecNoACL {
		return nil
	}
	if int64(count) > (size-filesecHeader)/aceSize {
		return fmt.Errorf("the access control list claims %d entries", count)
	}
	for i := range int64(count) {
		ace := sec[filesecHeader+i*aceSize:]
		if le.Uint32(ace[16:])&kauthACEKindMask == kauthACEPermit {
			return errPermits
		}
	}
	return nil
}
