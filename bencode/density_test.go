package bencode

import (
	"errors"
	"fmt"
	"strconv"
	"strings"
	"testing"

	"github.com/go-quicktest/qt"
)

// An empty dict takes 2 bytes, and a struct of a few hundred once it's decoded. Whether the values
// are wanted, skipped or kept encoded, input that's mostly containers is refused.
func TestDecodeTooManyContainers(t *testing.T) {
	type file struct {
		Length int64    `bencode:"length"`
		Path   []string `bencode:"path"`
	}
	type info struct {
		Files []file `bencode:"files"`
	}
	const n = 1 << 20
	for _, tc := range []struct {
		name, input string
		into        any
	}{
		{"JustOver", "d5:filesl" + strings.Repeat("d3:xxx0:e", n) + "ee", new(info)},
		{"Structs", "d5:filesl" + strings.Repeat("de", n) + "ee", new(info)},
		{"Lists", "l" + strings.Repeat("le", n) + "e", new([][]string)},
		{"Interface", "l" + strings.Repeat("le", n) + "e", new(any)},
		{"Skipped", "d1:xl" + strings.Repeat("de", n) + "ee", new(info)},
		{"Encoded", "l" + strings.Repeat("de", n) + "e", new(Bytes)},
	} {
		t.Run(tc.name, func(t *testing.T) {
			err := Unmarshal([]byte(tc.input), tc.into)
			var syntaxError *SyntaxError
			qt.Assert(t, qt.IsTrue(errors.As(err, &syntaxError)))
			qt.Check(t, qt.StringContains(err.Error(), "too many for the input size"))
		})
	}
	// The densest files that can be: names of one character.
	var i info
	qt.Assert(t, qt.IsNil(Unmarshal([]byte("d5:filesl"+strings.Repeat("d6:lengthi0e4:pathl1:aee", n)+"ee"), &i)))
	qt.Check(t, qt.HasLen(i.Files, n))
	// The densest in a v2 file tree.
	var b strings.Builder
	b.WriteString("d")
	for i := range n / 2 {
		name := strconv.FormatInt(int64(i), 36)
		fmt.Fprintf(&b, "%d:%sd0:d6:lengthi0eee", len(name), name)
	}
	b.WriteString("e")
	var tree map[string]map[string]file
	qt.Assert(t, qt.IsNil(Unmarshal([]byte(b.String()), &tree)))
	qt.Check(t, qt.HasLen(tree, n/2))
	// It's counted for each value of a stream.
	d := NewDecoder(strings.NewReader(strings.Repeat("le", 2*freeContainers)))
	for range 2 * freeContainers {
		qt.Assert(t, qt.IsNil(d.Decode(new([]string))))
	}
}
