package win32

import (
	"bytes"
	"encoding/binary"
	"slices"
	"strings"
	"testing"
	"unicode/utf16"
)

func TestJunctionEncodingRoundTripsThroughParse(t *testing.T) {
	t.Parallel()
	for target, substitute := range map[string]string{
		`C:\generated\runtimes\cache`: `\??\C:\generated\runtimes\cache`,
		`c:/generated/cache`:          `\??\c:\generated\cache`,
		`D:\a b\c\`:                   `\??\D:\a b\c`,
	} {
		data, err := encodeJunction(target)
		if err != nil {
			t.Fatalf("%s: %v", target, err)
		}
		tag, decoded, err := parseDirectoryLink(data)
		if err != nil {
			t.Fatalf("%s: %v", target, err)
		}
		if tag != TagMountPoint || decoded != substitute {
			t.Errorf("%s encodes tag %#x substitute %q, want mount point %q", target, tag, decoded, substitute)
		}
	}
}

func TestJunctionBufferLayoutMatchesTheHeaderWindowsDefines(t *testing.T) {
	t.Parallel()
	data, err := encodeJunction(`C:\a`)
	if err != nil {
		t.Fatal(err)
	}
	substitute, print := utf16.Encode([]rune(`\??\C:\a`)), utf16.Encode([]rune(`C:\a`))
	names := append(substitute, print...)
	if len(data) != 16+2*len(names) {
		t.Fatalf("buffer holds %d bytes, want %d", len(data), 16+2*len(names))
	}
	if tag := binary.LittleEndian.Uint32(data[0:4]); tag != TagMountPoint {
		t.Errorf("tag %#x, want %#x", tag, TagMountPoint)
	}
	if length := binary.LittleEndian.Uint16(data[4:6]); int(length) != 8+2*len(names) {
		t.Errorf("reparse data length %d, want %d", length, 8+2*len(names))
	}
	if reserved := binary.LittleEndian.Uint16(data[6:8]); reserved != 0 {
		t.Errorf("reserved %#x, want 0", reserved)
	}
	if offset := binary.LittleEndian.Uint16(data[8:10]); offset != 0 {
		t.Errorf("substitute offset %d, want 0", offset)
	}
	if length := binary.LittleEndian.Uint16(data[10:12]); int(length) != 2*len(substitute) {
		t.Errorf("substitute length %d, want %d", length, 2*len(substitute))
	}
	if offset := binary.LittleEndian.Uint16(data[12:14]); int(offset) != 2*len(substitute) {
		t.Errorf("print offset %d, want %d", offset, 2*len(substitute))
	}
	if length := binary.LittleEndian.Uint16(data[14:16]); int(length) != 2*len(print) {
		t.Errorf("print length %d, want %d", length, 2*len(print))
	}
	var encoded []byte
	for _, unit := range names {
		encoded = append(encoded, byte(unit), byte(unit>>8))
	}
	if !bytes.Equal(data[16:], encoded) {
		t.Errorf("names hold %x, want %x", data[16:], encoded)
	}
}

func TestParseDecodesTheSymbolicLinkLayoutAfterItsFlags(t *testing.T) {
	t.Parallel()
	substitute := utf16.Encode([]rune(`C:\dart`))
	data := make([]byte, 20+2*len(substitute))
	binary.LittleEndian.PutUint32(data[0:4], TagSymlink)
	binary.LittleEndian.PutUint16(data[4:6], uint16(12+2*len(substitute)))
	binary.LittleEndian.PutUint16(data[10:12], uint16(2*len(substitute)))
	for index, unit := range substitute {
		binary.LittleEndian.PutUint16(data[20+2*index:], unit)
	}
	tag, decoded, err := parseDirectoryLink(data)
	if err != nil {
		t.Fatal(err)
	}
	if tag != TagSymlink || decoded != `C:\dart` {
		t.Fatalf("decoded tag %#x target %q", tag, decoded)
	}
	if _, _, err := parseDirectoryLink(data[:18]); err == nil {
		t.Fatal("a truncated symbolic link buffer is accepted")
	}
}

func TestParseRefusesMalformedAndForeignBuffers(t *testing.T) {
	t.Parallel()
	valid, err := encodeJunction(`C:\a\b`)
	if err != nil {
		t.Fatal(err)
	}
	forge := func(change func([]byte)) []byte {
		forged := slices.Clone(valid)
		change(forged)
		return forged
	}
	for name, forged := range map[string][]byte{
		"truncated header":           valid[:12],
		"length disagreement":        forge(func(data []byte) { binary.LittleEndian.PutUint16(data[4:6], 5) }),
		"empty substitute":           forge(func(data []byte) { binary.LittleEndian.PutUint16(data[10:12], 0) }),
		"odd substitute length":      forge(func(data []byte) { binary.LittleEndian.PutUint16(data[10:12], 11) }),
		"odd substitute offset":      forge(func(data []byte) { binary.LittleEndian.PutUint16(data[8:10], 1) }),
		"substitute past the buffer": forge(func(data []byte) { binary.LittleEndian.PutUint16(data[10:12], 1<<9) }),
		"foreign reparse tag":        forge(func(data []byte) { binary.LittleEndian.PutUint32(data[0:4], 0x8000001b) }),
		"truncated symbolic link tag": forge(func(data []byte) {
			binary.LittleEndian.PutUint32(data[0:4], TagSymlink)
			binary.LittleEndian.PutUint16(data[4:6], 8)
		}),
	} {
		if _, _, err := parseDirectoryLink(forged); err == nil {
			t.Errorf("%s is accepted", name)
		}
	}
}

func TestJunctionSubstituteRefusesRemoteRelativeAndRootTargets(t *testing.T) {
	t.Parallel()
	for _, target := range []string{`\\srv\share\cache`, `//srv/share/cache`} {
		if _, err := junctionSubstitute(target); err == nil || !strings.Contains(err.Error(), "remote") {
			t.Errorf("%q is not refused as a remote share: %v", target, err)
		}
	}
	for _, target := range []string{`C:cache`, `generated\cache`, `cache`, ``, `C:\`, `D:`} {
		if substitute, err := junctionSubstitute(target); err == nil {
			t.Errorf("%q is accepted as %q", target, substitute)
		}
	}
}
