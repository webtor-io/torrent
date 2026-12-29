package metainfo

import (
	"fmt"
	"strings"
	"testing"

	"github.com/go-quicktest/qt"
)

// Services list the files of an info without validating it, so decoding has to refuse one whose paths
// would take gigabytes. See also TestValidateInfoV2FileTreePathCost.
func TestUnmarshalInfoFileTreePathCost(t *testing.T) {
	infoWithDirs := func(depth, numFiles int) *MetaInfo {
		var b strings.Builder
		b.WriteString("d9:file tree")
		b.WriteString(strings.Repeat("d250:"+strings.Repeat("d", 250), depth) + "d")
		for i := range numFiles {
			name := fmt.Sprintf("%06d", i)
			fmt.Fprintf(&b, "%d:%sd0:d6:lengthi0eee", len(name), name)
		}
		b.WriteString(strings.Repeat("e", depth+1) + "12:meta versioni2e4:name1:x12:piece lengthi16384ee")
		return &MetaInfo{InfoBytes: []byte(b.String())}
	}
	_, err := infoWithDirs(50, 5000).UnmarshalInfo()
	qt.Check(t, qt.ErrorMatches(err, ".*file tree paths cost.*"))
	info, err := infoWithDirs(4, 5000).UnmarshalInfo()
	qt.Assert(t, qt.IsNil(err))
	qt.Check(t, qt.HasLen(info.UpvertedFiles(), 5000))
}
