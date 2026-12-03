package win32

import (
	"encoding/binary"
	"fmt"
	"strings"
	"unicode/utf16"
)

// The reparse tags of Windows directory links: a local-directory junction
// (mount point) and a symbolic link. Any other reparse tag is a point whose
// body this estate does not own, and parsing refuses it rather than guess what
// it traverses.
const (
	TagMountPoint uint32 = 0xA0000003 // IO_REPARSE_TAG_MOUNT_POINT
	TagSymlink    uint32 = 0xA000000C // IO_REPARSE_TAG_SYMLINK
)

// parseDirectoryLink decodes the reparse point a directory link holds: its tag
// and the substitute name it follows. Both supported tags carry the same four
// name fields after the 8-byte header, but the symbolic link's Flags member
// delays its names to byte 20 where the junction's begin at 16. A buffer that
// is truncated, disagrees with its own length, holds a name outside itself, or
// holds any other tag fails, named by its defect.
func parseDirectoryLink(data []byte) (uint32, string, error) {
	if len(data) < 16 {
		return 0, "", fmt.Errorf("reparse buffer holds %d bytes, fewer than its 16-byte header", len(data))
	}
	tag := binary.LittleEndian.Uint32(data[0:4])
	if length := int(binary.LittleEndian.Uint16(data[4:6])); length+8 != len(data) {
		return tag, "", fmt.Errorf("reparse buffer holds %d bytes while its header names %d", len(data), length+8)
	}
	names := 16
	if tag == TagSymlink {
		if len(data) < 20 {
			return tag, "", fmt.Errorf("symlink reparse buffer holds %d bytes, fewer than its 20-byte header", len(data))
		}
		names = 20
	} else if tag != TagMountPoint {
		return tag, "", fmt.Errorf("reparse tag %#x is not a supported directory link", tag)
	}
	substitute, err := decodeReparseName(data, names,
		int(binary.LittleEndian.Uint16(data[8:10])), int(binary.LittleEndian.Uint16(data[10:12])))
	if err != nil {
		return tag, "", err
	}
	return tag, substitute, nil
}

// decodeReparseName decodes one UTF-16 name span, whose byte offset is counted
// from the names at names; the span must sit wholly inside the buffer.
func decodeReparseName(data []byte, names, offset, length int) (string, error) {
	if offset%2 != 0 || length%2 != 0 || length == 0 || offset+length > len(data)-names {
		return "", fmt.Errorf("reparse name span %d+%d is malformed", offset, length)
	}
	encoded := make([]uint16, length/2)
	for index := range encoded {
		encoded[index] = binary.LittleEndian.Uint16(data[names+offset+2*index:])
	}
	return string(utf16.Decode(encoded)), nil
}

// junctionSubstitute maps a local directory to the NT object name a junction's
// reparse point holds. A junction cannot target a remote share, and a bare
// drive's object name resolves to a current directory rather than its root, so
// both refuse, as does anything but an absolute path beneath a drive.
func junctionSubstitute(target string) (string, error) {
	if strings.HasPrefix(target, `\\`) || strings.HasPrefix(target, `//`) {
		return "", fmt.Errorf("a junction cannot target the remote share %s", target)
	}
	local := strings.TrimRight(strings.ReplaceAll(target, "/", `\`), `\`)
	if len(local) < 4 || local[1] != ':' || local[2] != '\\' ||
		!('A' <= local[0] && local[0] <= 'Z' || 'a' <= local[0] && local[0] <= 'z') {
		return "", fmt.Errorf("a junction targets a directory beneath a local drive root: %s", target)
	}
	return `\??\` + local, nil
}

// encodeJunction builds the reparse buffer FSCTL_SET_REPARSE_POINT takes to
// bind a junction to a local directory: the substitute name carries the link,
// the print name shows the plain path.
func encodeJunction(target string) ([]byte, error) {
	substitute, err := junctionSubstitute(target)
	if err != nil {
		return nil, err
	}
	sub := utf16.Encode([]rune(substitute))
	print := utf16.Encode([]rune(strings.TrimPrefix(substitute, `\??\`)))
	names := append(sub, print...)
	data := make([]byte, 16+2*len(names))
	binary.LittleEndian.PutUint32(data[0:4], TagMountPoint)
	binary.LittleEndian.PutUint16(data[4:6], uint16(8+2*len(names)))
	binary.LittleEndian.PutUint16(data[8:10], 0)
	binary.LittleEndian.PutUint16(data[10:12], uint16(2*len(sub)))
	binary.LittleEndian.PutUint16(data[12:14], uint16(2*len(sub)))
	binary.LittleEndian.PutUint16(data[14:16], uint16(2*len(print)))
	for index, unit := range names {
		binary.LittleEndian.PutUint16(data[16+2*index:], unit)
	}
	return data, nil
}
