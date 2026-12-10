package ledger

import (
	"maps"

	"github.com/bharathvbcr/Vani/internal/posting"
)

// cowShards is the number of independent hash shards in a cowMap. At 60k-150k
// postings, each shard holds ~230-585 entries, so a small tail append clones
// only the few shards it touches (~0.4% per key) and shares the rest by pointer
// with previous immutable readerStates.
const cowShards = 256

// cowMap is an immutable, lock-free sharded map keyed by posting.Key.
// Once constructed via cowEditor.finish, its shards are never mutated.
type cowMap[V any] struct {
	shards [cowShards]map[posting.Key]V
	count  int
}

func newEmptyCowMap[V any]() *cowMap[V] {
	return &cowMap[V]{}
}

// keyShard hashes k into [0, cowShards) using FNV-1a.
func keyShard(k posting.Key) uint32 {
	const (
		offset32 = 2166136261
		prime32  = 16777619
	)
	var h uint32 = offset32
	for i := 0; i < len(k); i++ {
		h ^= uint32(k[i])
		h *= prime32
	}
	return h & (cowShards - 1)
}

func (m *cowMap[V]) get(k posting.Key) (V, bool) {
	if m == nil {
		var zero V
		return zero, false
	}
	sh := m.shards[keyShard(k)]
	if sh == nil {
		var zero V
		return zero, false
	}
	v, ok := sh[k]
	return v, ok
}

func (m *cowMap[V]) len() int {
	if m == nil {
		return 0
	}
	return m.count
}

func (m *cowMap[V]) forEach(fn func(posting.Key, V)) {
	if m == nil {
		return
	}
	for _, sh := range m.shards {
		for k, v := range sh {
			fn(k, v)
		}
	}
}

// cowEditor builds a new immutable cowMap from scratch (newCowEditor) or by
// copy-on-write over an existing immutable cowMap (editCowMap).
type cowEditor[V any] struct {
	m     cowMap[V]
	owned [cowShards]bool
	fresh bool // true when built from empty: all shards are owned from the start
}

func newCowEditor[V any]() *cowEditor[V] {
	return &cowEditor[V]{fresh: true}
}

func editCowMap[V any](base *cowMap[V]) *cowEditor[V] {
	if base == nil {
		return newCowEditor[V]()
	}
	return &cowEditor[V]{m: *base}
}

func (e *cowEditor[V]) ownShard(idx uint32) map[posting.Key]V {
	if !e.fresh && !e.owned[idx] {
		if prev := e.m.shards[idx]; prev != nil {
			e.m.shards[idx] = maps.Clone(prev)
		} else {
			e.m.shards[idx] = map[posting.Key]V{}
		}
		e.owned[idx] = true
	} else if e.m.shards[idx] == nil {
		e.m.shards[idx] = map[posting.Key]V{}
	}
	return e.m.shards[idx]
}

func (e *cowEditor[V]) get(k posting.Key) (V, bool) {
	sh := e.m.shards[keyShard(k)]
	if sh == nil {
		var zero V
		return zero, false
	}
	v, ok := sh[k]
	return v, ok
}

func (e *cowEditor[V]) set(k posting.Key, v V) {
	idx := keyShard(k)
	sh := e.ownShard(idx)
	if _, exists := sh[k]; !exists {
		e.m.count++
	}
	sh[k] = v
}

func (e *cowEditor[V]) del(k posting.Key) {
	idx := keyShard(k)
	sh := e.m.shards[idx]
	if sh == nil {
		return
	}
	if _, exists := sh[k]; !exists {
		return
	}
	sh = e.ownShard(idx)
	delete(sh, k)
	e.m.count--
}

func (e *cowEditor[V]) finish() *cowMap[V] {
	out := e.m
	return &out
}

// cowSlotEditor wraps cowEditor[*slot] and ensures any existing *slot shared
// with a previous immutable readerState is cloned (including its Annotations
// map) before fold mutates it.
type cowSlotEditor struct {
	ed     *cowEditor[*slot]
	cloned map[posting.Key]struct{} // keys already owned by this edit batch
}

func newCowSlotEditor() *cowSlotEditor {
	return &cowSlotEditor{ed: newCowEditor[*slot]()}
}

func editCowSlots(base *cowMap[*slot]) *cowSlotEditor {
	if base == nil {
		return newCowSlotEditor()
	}
	return &cowSlotEditor{ed: editCowMap(base)}
}

// slotFor returns a mutable *slot for e.Key belonging exclusively to this edit
// batch, cloning an existing shared slot on first touch.
func (s *cowSlotEditor) slotFor(e Event) *slot {
	existing, ok := s.ed.get(e.Key)
	if !ok {
		sl := &slot{Record: Record{Key: e.Key, Annotations: map[string]string{}, FirstSeen: e.At}}
		s.ed.set(e.Key, sl)
		if !s.ed.fresh {
			if s.cloned == nil {
				s.cloned = map[posting.Key]struct{}{}
			}
			s.cloned[e.Key] = struct{}{}
		}
		return sl
	}
	if s.ed.fresh {
		return existing
	}
	if _, owned := s.cloned[e.Key]; owned {
		return existing
	}
	cp := &slot{Record: cloneRecord(&existing.Record)}
	s.ed.set(e.Key, cp)
	if s.cloned == nil {
		s.cloned = map[posting.Key]struct{}{}
	}
	s.cloned[e.Key] = struct{}{}
	return cp
}

func (s *cowSlotEditor) finish() *cowMap[*slot] {
	return s.ed.finish()
}
