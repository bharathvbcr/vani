package semantic

import (
	"encoding/binary"
	"errors"
	"fmt"
	"hash/crc32"
	"io"
	"math"
	"os"

	"github.com/bharathvbcr/Vani/internal/atomicfile"
)

// The vector-cache delta journal (semantic-vectors.journal) appends newly
// mutated vectors alongside semantic-vectors.json so incremental saves run in
// O(K) time instead of rewriting the full JSON snapshot. It is append-only,
// little-endian, and CRC32-checked:
//
//	header: "VANIVCJ\0" | u32 format(1) | u64 generation
//	record: u32 recLen | u16 keyLen | [keyLen]B UTF-8 key | u64 seq | u16 dim | f32 x dim | u32 crc32
//
// recLen counts the bytes after itself (body + trailing crc32), so a record is
// 4+recLen bytes on disk. The IEEE CRC32 covers the body bytes between recLen
// and the checksum. The header's generation matches the compacted
// semantic-vectors.json snapshot; compaction bumps generation and atomically
// replaces both files under semantic-vectors.lock.
const (
	vectorsJournalFileName = "semantic-vectors.journal"

	vecJournalMagic   = "VANIVCJ\x00"
	vecJournalFormat  = 1
	vecJournalHdrSize = 8 + 4 + 8 // 8-byte magic + u32 format + u64 generation = 20 bytes

	maxVectorKeyLen     = 4096
	journalRecFixedBody = 2 + 8 + 2 // keyLen(u16) + seq(u64) + dim(u16)
	minJournalRecLen    = journalRecFixedBody + 1 + 4 + 4
	maxJournalRecLen    = journalRecFixedBody + maxVectorKeyLen + 4*maxVectorDim + 4
)

// Compaction thresholds for semantic-vectors.journal. Variables only so tests
// can exercise compaction without writing 8 MiB or 2,500 records.
var (
	vectorJournalMaxBytes   int64 = 8 << 20 // 8 MiB
	vectorJournalMaxRecords       = 2500
)

func encodeJournalHeader(gen uint64) []byte {
	b := make([]byte, 0, vecJournalHdrSize)
	b = append(b, vecJournalMagic...)
	b = binary.LittleEndian.AppendUint32(b, vecJournalFormat)
	b = binary.LittleEndian.AppendUint64(b, gen)
	return b
}

// parseJournalHeader parses the fixed header from b. An incomplete header whose
// bytes match the magic prefix is reported as torn (crash during creation), not
// ErrCache; non-matching magic or an unknown format version is ErrCache.
func parseJournalHeader(b []byte) (gen uint64, torn bool, err error) {
	if k := min(len(b), len(vecJournalMagic)); string(b[:k]) != vecJournalMagic[:k] {
		return 0, false, fmt.Errorf("%w: vector journal has invalid magic", ErrCache)
	}
	if len(b) < vecJournalHdrSize {
		return 0, true, nil
	}
	o := len(vecJournalMagic)
	if f := binary.LittleEndian.Uint32(b[o:]); f != vecJournalFormat {
		return 0, false, fmt.Errorf("%w: vector journal has format %d, want %d", ErrCache, f, vecJournalFormat)
	}
	gen = binary.LittleEndian.Uint64(b[o+4:])
	return gen, false, nil
}

// encodeJournalRecord appends one binary delta record to dst.
func encodeJournalRecord(dst []byte, key string, seq uint64, vec []float32) ([]byte, error) {
	if len(key) == 0 || len(key) > maxVectorKeyLen || !validVectorKey(key) {
		return nil, fmt.Errorf("%w: invalid vector key length %d", ErrCache, len(key))
	}
	dim := len(vec)
	if dim == 0 || dim > maxVectorDim {
		return nil, fmt.Errorf("%w: vector width %d out of range", ErrCache, dim)
	}
	bodyLen := journalRecFixedBody + len(key) + 4*dim
	recLen := uint32(bodyLen + 4)
	start := len(dst)
	dst = binary.LittleEndian.AppendUint32(dst, recLen)
	dst = binary.LittleEndian.AppendUint16(dst, uint16(len(key)))
	dst = append(dst, key...)
	dst = binary.LittleEndian.AppendUint64(dst, seq)
	dst = binary.LittleEndian.AppendUint16(dst, uint16(dim))
	for _, x := range vec {
		dst = binary.LittleEndian.AppendUint32(dst, math.Float32bits(x))
	}
	sum := crc32.ChecksumIEEE(dst[start+4:])
	dst = binary.LittleEndian.AppendUint32(dst, sum)
	return dst, nil
}

// replayJournalBytes parses sequential delta records from data (which begins at
// file offset baseOff) into entries. Any key in skipKeys is not overwritten in
// entries (so unsaved local mutations survive a tail replay), while nextSeq is
// still advanced past its seq.
//
// A truncated tail at EOF or a trailing record whose CRC32 fails is treated as
// a crash tear (torn=true) and replay stops cleanly at the last valid offset.
// Corruption before EOF or a malformed record with a valid CRC32 is ErrCache.
func replayJournalBytes(
	data []byte,
	baseOff int64,
	entries map[string]*vecEntry,
	skipKeys map[string]struct{},
	nextSeq uint64,
) (newNextSeq uint64, validEnd int64, count int, torn bool, err error) {
	newNextSeq = nextSeq
	off := 0
	total := len(data)
	for off < total {
		rem := total - off
		if rem < 4 {
			return newNextSeq, baseOff + int64(off), count, true, nil
		}
		recLen := int(binary.LittleEndian.Uint32(data[off : off+4]))
		if off+4+recLen > total {
			// Truncated record at EOF (crash tear mid-append).
			if recLen < minJournalRecLen || recLen > maxJournalRecLen {
				// Even if length prefix itself was torn/garbage at EOF, check if
				// remaining bytes are less than a full record; treat as torn tail.
				return newNextSeq, baseOff + int64(off), count, true, nil
			}
			return newNextSeq, baseOff + int64(off), count, true, nil
		}
		if recLen < minJournalRecLen || recLen > maxJournalRecLen {
			return newNextSeq, baseOff + int64(off), count, false, fmt.Errorf("%w: vector journal record at %d has invalid length %d", ErrCache, baseOff+int64(off), recLen)
		}
		rec := data[off : off+4+recLen]
		body := rec[4 : len(rec)-4]
		wantCRC := binary.LittleEndian.Uint32(rec[len(rec)-4:])
		if crc32.ChecksumIEEE(body) != wantCRC {
			if off+4+recLen == total {
				// Trailing record failed checksum: crash tear mid-write.
				return newNextSeq, baseOff + int64(off), count, true, nil
			}
			return newNextSeq, baseOff + int64(off), count, false, fmt.Errorf("%w: vector journal checksum mismatch at offset %d", ErrCache, baseOff+int64(off))
		}
		keyLen := int(binary.LittleEndian.Uint16(body[0:2]))
		if keyLen == 0 || keyLen > maxVectorKeyLen || 2+keyLen+8+2 > len(body) {
			return newNextSeq, baseOff + int64(off), count, false, fmt.Errorf("%w: vector journal record at %d has invalid key length %d", ErrCache, baseOff+int64(off), keyLen)
		}
		key := string(body[2 : 2+keyLen])
		if !validVectorKey(key) {
			return newNextSeq, baseOff + int64(off), count, false, fmt.Errorf("%w: vector journal record at %d holds a malformed key", ErrCache, baseOff+int64(off))
		}
		seq := binary.LittleEndian.Uint64(body[2+keyLen : 10+keyLen])
		dim := int(binary.LittleEndian.Uint16(body[10+keyLen : 12+keyLen]))
		vecBytes := body[12+keyLen:]
		if dim == 0 || dim > maxVectorDim || len(vecBytes) != 4*dim {
			return newNextSeq, baseOff + int64(off), count, false, fmt.Errorf("%w: vector journal record at %d has invalid vector width %d (%d bytes)", ErrCache, baseOff+int64(off), dim, len(vecBytes))
		}
		vec, derr := decodeVecBytes(vecBytes, dim)
		if derr != nil {
			return newNextSeq, baseOff + int64(off), count, false, fmt.Errorf("%w: vector journal record at %d: %v", ErrCache, baseOff+int64(off), derr)
		}
		if _, skip := skipKeys[key]; !skip {
			entries[key] = &vecEntry{vec: vec, seq: seq}
		}
		if seq >= newNextSeq {
			newNextSeq = seq + 1
		}
		count++
		off += 4 + recLen
	}
	return newNextSeq, baseOff + int64(off), count, false, nil
}

type journalReplayResult struct {
	exists   bool
	info     os.FileInfo
	gen      uint64
	matched  bool
	tornHdr  bool
	tornTail bool
	validEnd int64
	records  int
	nextSeq  uint64
}

// replayJournalFile opens journalPath (if present), verifies its header against
// wantGen, and replays records from startOff (at least vecJournalHdrSize) into
// entries. A missing file, a torn header, or a mismatched generation returns
// nil error with matched=false so the caller can ignore stale journals or
// compact cleanly.
func replayJournalFile(
	journalPath string,
	wantGen uint64,
	startOff int64,
	entries map[string]*vecEntry,
	skipKeys map[string]struct{},
	nextSeq uint64,
) (journalReplayResult, error) {
	var res journalReplayResult
	res.nextSeq = nextSeq

	f, err := atomicfile.OpenRead(journalPath)
	if errors.Is(err, os.ErrNotExist) {
		return res, nil
	}
	if err != nil {
		return res, fmt.Errorf("%w: %v", ErrCache, err)
	}
	defer f.Close()

	st, err := f.Stat()
	if err != nil {
		return res, fmt.Errorf("%w: stat journal: %v", ErrCache, err)
	}
	res.exists = true
	res.info = st
	size := st.Size()
	if size > MaxCacheBytes {
		return res, fmt.Errorf("%w: %s is larger than %d bytes", ErrCache, journalPath, MaxCacheBytes)
	}

	var hdrBuf [vecJournalHdrSize]byte
	hn, err := f.ReadAt(hdrBuf[:], 0)
	if err != nil && !errors.Is(err, io.EOF) {
		return res, fmt.Errorf("%w: read journal header: %v", ErrCache, err)
	}
	if int64(hn) > size {
		hn = int(size)
	}
	gen, tornHdr, err := parseJournalHeader(hdrBuf[:hn])
	if err != nil {
		return res, err
	}
	if tornHdr {
		res.tornHdr = true
		return res, nil
	}
	res.gen = gen
	if gen != wantGen {
		return res, nil
	}
	res.matched = true

	if startOff < vecJournalHdrSize {
		startOff = vecJournalHdrSize
	}
	if startOff > size {
		startOff = vecJournalHdrSize
	}
	if size == startOff {
		res.validEnd = startOff
		return res, nil
	}
	tail := make([]byte, size-startOff)
	if _, err := io.ReadFull(io.NewSectionReader(f, startOff, size-startOff), tail); err != nil {
		return res, fmt.Errorf("%w: read journal: %v", ErrCache, err)
	}
	newNextSeq, validEnd, count, tornTail, err := replayJournalBytes(tail, startOff, entries, skipKeys, nextSeq)
	if err != nil {
		return res, err
	}
	res.nextSeq = newNextSeq
	res.validEnd = validEnd
	res.records = count
	res.tornTail = tornTail
	return res, nil
}
