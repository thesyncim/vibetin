package tin

import (
	"sync"

	"github.com/thesyncim/vibemem"
)

const (
	// tinSlabMinBytes is the threshold for backing strictly-scoped stream
	// read/write and pooled SealedReadScratch buffers with the shared
	// vibemem.TieredSlab.
	tinSlabMinBytes = 64 << 10
	// tinSlabSlotBytes and tinSlabPoolSlots bound the 64 KiB stream I/O tier
	// at 2 MiB.
	tinSlabSlotBytes = 64 << 10
	tinSlabPoolSlots = 32
	// tinOverflowSlabBytes and tinOverflowSlabSlots bound the 256 KiB scratch
	// tier at 2 MiB. Larger strictly-scoped buffers spill through anonymous
	// mmap mappings and fall back to the Go heap when exhausted or unavailable.
	tinOverflowSlabBytes = 256 << 10
	tinOverflowSlabSlots = 8
)

var (
	tinSlabOnce sync.Once
	tinSlabPool *vibemem.TieredSlab
)

func sharedTinSlab() *vibemem.TieredSlab {
	tinSlabOnce.Do(func() {
		s, err := vibemem.NewTieredSlab(
			[]vibemem.SlabTier{
				{Size: tinSlabSlotBytes, Capacity: tinSlabPoolSlots},
				{Size: tinOverflowSlabBytes, Capacity: tinOverflowSlabSlots},
			},
			true,
		)
		if err == nil {
			tinSlabPool = s
		}
	})
	return tinSlabPool
}

func acquireTinSlab(minBytes int) vibemem.SlabLease {
	if minBytes <= 0 {
		return vibemem.SlabLease{}
	}
	if minBytes >= tinSlabMinBytes {
		if pool := sharedTinSlab(); pool != nil {
			return pool.Acquire(minBytes)
		}
	}
	return vibemem.SlabLease{}
}

func growTinSlab(l *vibemem.SlabLease, minBytes int) []byte {
	if buf := l.Bytes(); cap(buf) >= minBytes {
		return buf[:minBytes]
	}
	next := acquireTinSlab(minBytes)
	l.Release()
	*l = next
	if buf := l.Bytes(); buf != nil {
		return buf[:minBytes]
	}
	return make([]byte, minBytes)
}

// tinStreamBufLease leases a 64 KiB off-heap slab slot for streaming CRC/open/
// write loops, falling back cleanly to streamCRCBufPool (32 KiB) when tier 0
// is full.
type tinStreamBufLease struct {
	slab   vibemem.SlabLease
	pooled *[]byte
}

func acquireTinStreamBuf() (tinStreamBufLease, []byte) {
	if pool := sharedTinSlab(); pool != nil {
		if lease, ok := pool.AcquireTier(0, tinSlabSlotBytes); ok {
			return tinStreamBufLease{slab: lease}, lease.Bytes()
		}
	}
	bp := streamCRCBufPool.Get(32 * 1024)
	return tinStreamBufLease{pooled: bp}, (*bp)[:32*1024]
}

func (l *tinStreamBufLease) release() {
	if l == nil {
		return
	}
	l.slab.Release()
	if l.pooled != nil {
		streamCRCBufPool.Put(l.pooled)
		l.pooled = nil
	}
}
