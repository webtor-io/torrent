package metainfo

import (
	"testing"

	"github.com/go-quicktest/qt"

	"github.com/anacrolix/torrent/merkle"
)

func TestHashForPiecePad(t *testing.T) {
	for blocks := 1; blocks <= 1<<10; blocks *= 2 {
		qt.Check(t, qt.Equals(HashForPiecePad(int64(blocks)*merkle.BlockSize), merkle.Root(make([][32]byte, blocks))))
	}
}
