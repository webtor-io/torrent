package torrent

import (
	"fmt"

	"github.com/anacrolix/log"

	"github.com/RoaringBitmap/roaring"
	g "github.com/anacrolix/generics"
	"github.com/anacrolix/torrent/internal/check"
	requestStrategy "github.com/anacrolix/torrent/internal/request-strategy"
)

// It's probably possible to track whether the piece moves around in the btree to be more efficient
// about triggering request updates.
func (t *Torrent) updatePieceRequestOrderPiece(pieceIndex int) (changed bool) {
	if t.storage == nil {
		return false
	}
	pro, ok := t.cl.pieceRequestOrder[t.clientPieceRequestOrderKey()]
	if !ok {
		return false
	}
	key := t.pieceRequestOrderKey(pieceIndex)
	if t.hasStorageCap() {
		return pro.pieces.Update(key, t.requestStrategyPieceOrderState(pieceIndex))
	}
	// TODO: This might eject a piece that could count toward being unverified?
	pending := !t.ignorePieceForRequests(pieceIndex)
	if pending {
		newState := t.requestStrategyPieceOrderState(pieceIndex)
		old := pro.pieces.Add(key, newState)
		return old.Ok && old.Value != newState
	} else {
		return pro.pieces.Delete(key)
	}
}

func (t *Torrent) clientPieceRequestOrderKey() clientPieceRequestOrderKeySumType {
	if t.storage.Capacity == nil {
		return clientPieceRequestOrderRegularTorrentKey{t}
	}
	return clientPieceRequestOrderSharedStorageTorrentKey{t.storage.Capacity}
}

func (t *Torrent) deletePieceRequestOrder() {
	if t.storage == nil {
		return
	}
	cpro := t.cl.pieceRequestOrder
	key := t.clientPieceRequestOrderKey()
	pro := cpro[key]
	for i := range t.numPieces() {
		pro.pieces.Delete(t.pieceRequestOrderKey(i))
	}
	delete(pro.torrents, t)
	if pro.pieces.Len() == 0 {
		delete(cpro, key)
	}
}

func (t *Torrent) initPieceRequestOrder() {
	if t.storage == nil {
		return
	}
	g.MakeMapIfNil(&t.cl.pieceRequestOrder)
	key := t.clientPieceRequestOrderKey()
	cpro := t.cl.pieceRequestOrder
	if _, ok := cpro[key]; !ok {
		value := clientPieceRequestOrderValue{
			pieces: requestStrategy.NewPieceOrder(requestStrategy.NewAjwernerBtree(), t.numPieces()),
		}
		g.MakeMap(&value.torrents)
		cpro[key] = value
	}
	g.MapMustAssignNew(cpro[key].torrents, t, struct{}{})
}

func (t *Torrent) addRequestOrderPiece(i int) {
	if t.storage == nil {
		return
	}
	pro := t.getPieceRequestOrder()
	key := t.pieceRequestOrderKey(i)
	if t.hasStorageCap() || !t.ignorePieceForRequests(i) {
		pro.Add(key, t.requestStrategyPieceOrderState(i))
	}
}

func (t *Torrent) getPieceRequestOrder() *requestStrategy.PieceRequestOrder {
	if t.storage == nil {
		return nil
	}
	return t.cl.pieceRequestOrder[t.clientPieceRequestOrderKey()].pieces
}

// Reports pending pieces that aren't the pieces wanted from the piece request order. It walks the
// request order of every torrent in the client, and needData calls it under the client lock for each
// piece while the info is being set, so it only runs with check.Enabled.
func (t *Torrent) checkPendingPiecesMatchesRequestOrder() {
	if !check.Enabled {
		return
	}
	if mismatch := t.pendingPiecesRequestOrderMismatch(); mismatch != "" {
		// The request order is still being reconciled with _pendingPieces right after metadata
		// arrives over the extension protocol. Panicking here would kill a live request for a
		// mismatch that is transient, so report instead.
		t.logger.Levelf(log.Warning, "%v", mismatch)
	}
}

func (t *Torrent) pendingPiecesRequestOrderMismatch() string {
	pro := t.getPieceRequestOrder()
	if pro == nil {
		// Not set up yet: v2 piece layers are applied while the info is still being set.
		return ""
	}
	short := *t.canonicalShortInfohash()
	var proBitmap roaring.Bitmap
	for item := range pro.Iter() {
		if item.Key.InfoHash.Value() != short {
			continue
		}
		if item.State.Priority == PiecePriorityNone {
			continue
		}
		if t.ignorePieceForRequests(item.Key.Index) {
			continue
		}
		proBitmap.Add(uint32(item.Key.Index))
	}
	// Pieces without a hash stay pending so their v2 hashes are fetched, but can't be requested.
	pending := t._pendingPieces.Clone()
	t._pendingPieces.Iterate(func(i uint32) bool {
		if !t.piece(int(i)).haveHash() {
			pending.Remove(i)
		}
		return true
	})
	if proBitmap.Equals(pending) {
		return ""
	}
	intersection := roaring.And(&proBitmap, pending)
	return fmt.Sprintf("piece request order has %v and pending pieces has %v",
		roaring.AndNot(&proBitmap, intersection), roaring.AndNot(pending, intersection))
}
