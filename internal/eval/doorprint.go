// Package eval's posting-door fingerprints.
//
// The file is Lappi's qd-posting-heldout.v1: 8-word grams, 128 MinHash permutations,
// BLAKE2b. Tokenization uses CPython's Unicode 16.0.0 str.lower() and \w+ tables
// (matching Lappi-decision's pyunicode) and enforces the 1 MiB posting byte cap.
// The door in Lappi remains the judge at train time.
package eval

import (
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"math/big"
	"math/bits"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/bharathvbcr/Vani/internal/atomicfile"
	"github.com/bharathvbcr/Vani/internal/filelock"
	"github.com/bharathvbcr/Vani/internal/posting"
)

const (
	// DoorFormat is the posting door's format string.
	DoorFormat = "qd-posting-heldout.v1"
	// DoorNgramN is the door's word-gram width.
	DoorNgramN = 8
	// DoorNumPerm is the door's permutation count.
	DoorNumPerm = 128
	// DoorSeed is the door CLI's default seed.
	DoorSeed = uint64(20260919)
	// DoorMaxPostingBytes is the maximum byte length of a signable posting,
	// matching MAX_POSTING_BYTES in Lappi-decision's posting_door.rs.
	DoorMaxPostingBytes = 1 << 20
)

// DoorPosting is one held-out posting the fingerprint export signs.
type DoorPosting struct {
	Key  string
	Text string
}

// DoorSkip names a posting skipped during fingerprint export and why.
type DoorSkip struct {
	Key    string
	Reason string
}

const blakeBlock = 128

var blakeIV = [8]uint64{
	0x6a09e667f3bcc908,
	0xbb67ae8584caa73b,
	0x3c6ef372fe94f82b,
	0xa54ff53a5f1d36f1,
	0x510e527fade682d1,
	0x9b05688c2b3e6c1f,
	0x1f83d9abfb41bd6b,
	0x5be0cd19137e2179,
}

var blakeSigma = [12][16]int{
	{0, 1, 2, 3, 4, 5, 6, 7, 8, 9, 10, 11, 12, 13, 14, 15},
	{14, 10, 4, 8, 9, 15, 13, 6, 1, 12, 0, 2, 11, 7, 5, 3},
	{11, 8, 12, 0, 5, 2, 15, 13, 10, 14, 3, 6, 7, 1, 9, 4},
	{7, 9, 3, 1, 13, 12, 11, 14, 2, 6, 5, 10, 4, 0, 15, 8},
	{9, 0, 5, 7, 2, 4, 10, 15, 14, 1, 11, 12, 6, 8, 3, 13},
	{2, 12, 6, 10, 0, 11, 8, 3, 4, 13, 7, 5, 15, 14, 1, 9},
	{12, 5, 1, 15, 14, 13, 4, 10, 0, 7, 6, 3, 9, 2, 8, 11},
	{13, 11, 7, 14, 12, 1, 3, 9, 5, 0, 15, 4, 8, 6, 2, 10},
	{6, 15, 14, 9, 11, 3, 0, 8, 12, 2, 13, 7, 1, 4, 10, 5},
	{10, 2, 8, 4, 7, 6, 1, 5, 15, 11, 9, 14, 3, 12, 13, 0},
	{0, 1, 2, 3, 4, 5, 6, 7, 8, 9, 10, 11, 12, 13, 14, 15},
	{14, 10, 4, 8, 9, 15, 13, 6, 1, 12, 0, 2, 11, 7, 5, 3},
}

func blakeG(v *[16]uint64, a, b, c, d int, x, y uint64) {
	v[a] = v[a] + v[b] + x
	v[d] = bitsRotate(v[d]^v[a], 32)
	v[c] = v[c] + v[d]
	v[b] = bitsRotate(v[b]^v[c], 24)
	v[a] = v[a] + v[b] + y
	v[d] = bitsRotate(v[d]^v[a], 16)
	v[c] = v[c] + v[d]
	v[b] = bitsRotate(v[b]^v[c], 63)
}

func bitsRotate(x uint64, n uint) uint64 {
	return (x >> n) | (x << (64 - n))
}

func blakeCompress(h *[8]uint64, block *[blakeBlock]byte, t uint64, last bool) {
	var m [16]uint64
	for i := range m {
		m[i] = binary.LittleEndian.Uint64(block[i*8 : i*8+8])
	}
	var v [16]uint64
	copy(v[:8], h[:])
	copy(v[8:], blakeIV[:])
	v[12] ^= t
	if last {
		v[14] = ^v[14]
	}
	for s := 0; s < 12; s++ {
		sig := &blakeSigma[s]
		blakeG(&v, 0, 4, 8, 12, m[sig[0]], m[sig[1]])
		blakeG(&v, 1, 5, 9, 13, m[sig[2]], m[sig[3]])
		blakeG(&v, 2, 6, 10, 14, m[sig[4]], m[sig[5]])
		blakeG(&v, 3, 7, 11, 15, m[sig[6]], m[sig[7]])
		blakeG(&v, 0, 5, 10, 15, m[sig[8]], m[sig[9]])
		blakeG(&v, 1, 6, 11, 12, m[sig[10]], m[sig[11]])
		blakeG(&v, 2, 7, 8, 13, m[sig[12]], m[sig[13]])
		blakeG(&v, 3, 4, 9, 14, m[sig[14]], m[sig[15]])
	}
	for i := 0; i < 8; i++ {
		h[i] ^= v[i] ^ v[i+8]
	}
}

// blake2bKeyed is one (key, digest length), with the key block already absorbed.
type blake2bKeyed struct {
	param     uint64
	hAfterKey [8]uint64
	keyBlock  *[blakeBlock]byte
	outLen    int
}

func newBlake2b(key []byte, outLen int) blake2bKeyed {
	param := uint64(0x01010000) ^ (uint64(len(key)) << 8) ^ uint64(outLen)
	h := blakeIV
	h[0] ^= param
	var keyBlock *[blakeBlock]byte
	if len(key) > 0 {
		var block [blakeBlock]byte
		copy(block[:], key)
		blakeCompress(&h, &block, blakeBlock, false)
		keyBlock = &block
	}
	return blake2bKeyed{param: param, hAfterKey: h, keyBlock: keyBlock, outLen: outLen}
}

func (k blake2bKeyed) state(msg []byte) [8]uint64 {
	if len(msg) == 0 {
		h := blakeIV
		h[0] ^= k.param
		if k.keyBlock != nil {
			blakeCompress(&h, k.keyBlock, blakeBlock, true)
		} else {
			var zero [blakeBlock]byte
			blakeCompress(&h, &zero, 0, true)
		}
		return h
	}
	h := k.hAfterKey
	var t uint64
	if k.keyBlock != nil {
		t = blakeBlock
	}
	rest := msg
	for len(rest) > blakeBlock {
		var block [blakeBlock]byte
		copy(block[:], rest[:blakeBlock])
		t += blakeBlock
		blakeCompress(&h, &block, t, false)
		rest = rest[blakeBlock:]
	}
	var block [blakeBlock]byte
	copy(block[:], rest)
	t += uint64(len(rest))
	blakeCompress(&h, &block, t, true)
	return h
}

func (k blake2bKeyed) digest(msg []byte) []byte {
	h := k.state(msg)
	out := make([]byte, 0, 64)
	var word [8]byte
	for _, w := range h {
		binary.LittleEndian.PutUint64(word[:], w)
		out = append(out, word[:]...)
	}
	return out[:k.outLen]
}

func (k blake2bKeyed) u64BE(msg []byte) uint64 {
	return binary.BigEndian.Uint64(k.digest(msg))
}

func wordGrams(text string) ([]uint64, error) {
	if len(text) > DoorMaxPostingBytes {
		return nil, fmt.Errorf("%d bytes of text; the bound is %d", len(text), DoorMaxPostingBytes)
	}
	if err := pyCheckAssigned(text); err != nil {
		return nil, err
	}
	words := pyWords(pyLower(text))
	if len(words) < DoorNgramN {
		return nil, nil
	}
	hasher := newBlake2b(nil, 8)
	out := make([]uint64, 0, len(words)-DoorNgramN+1)
	for i := 0; i+DoorNgramN <= len(words); i++ {
		joined := strings.Join(words[i:i+DoorNgramN], " ")
		out = append(out, hasher.u64BE([]byte(joined)))
	}
	slices.Sort(out)
	n := 0
	for _, v := range out {
		if n == 0 || out[n-1] != v {
			out[n] = v
			n++
		}
	}
	return out[:n], nil
}

const mersennePrime = uint64((1 << 61) - 1)

func mersenne() *big.Int {
	p := new(big.Int).Lsh(big.NewInt(1), 61)
	return p.Sub(p, big.NewInt(1))
}

type doorMinhashFamily struct {
	a         [DoorNumPerm]uint64
	b         [DoorNumPerm]uint64
	sigHasher blake2bKeyed
}

func newDoorMinhashFamily(seed uint64) doorMinhashFamily {
	material := fmt.Sprintf("qd_data.minhash.v1|%d", seed)
	key := newBlake2b(nil, 32).digest([]byte(material))
	keyed := newBlake2b(key, 32)
	p := mersenne()
	pm1 := new(big.Int).Sub(new(big.Int).Set(p), big.NewInt(1))
	f := doorMinhashFamily{
		sigHasher: newBlake2b(key, 8),
	}
	var idx [8]byte
	for i := 0; i < DoorNumPerm; i++ {
		binary.BigEndian.PutUint64(idx[:], uint64(i))
		blob := keyed.digest(idx[:])
		hi := new(big.Int).SetBytes(blob[:16])
		lo := new(big.Int).SetBytes(blob[16:])
		ai := new(big.Int).Mod(hi, pm1)
		ai.Add(ai, big.NewInt(1))
		bi := new(big.Int).Mod(lo, p)
		f.a[i] = ai.Uint64()
		f.b[i] = bi.Uint64()
	}
	return f
}

func (f *doorMinhashFamily) signature(grams []uint64) []uint64 {
	sig := make([]uint64, DoorNumPerm)
	for i := range sig {
		sig[i] = ^uint64(0)
	}
	var gram [8]byte
	for _, g := range grams {
		binary.BigEndian.PutUint64(gram[:], g)
		h := f.sigHasher.u64BE(gram[:])
		hMod := (h & mersennePrime) + (h >> 61)
		if hMod >= mersennePrime {
			hMod -= mersennePrime
		}
		for i := 0; i < DoorNumPerm; i++ {
			hi, lo := bits.Mul64(f.a[i], hMod)
			lo61 := lo & mersennePrime
			hi61 := (hi << 3) | (lo >> 61)
			sum := lo61 + hi61 + f.b[i]
			sum = (sum & mersennePrime) + (sum >> 61)
			if sum >= mersennePrime {
				sum -= mersennePrime
			}
			if sum < sig[i] {
				sig[i] = sum
			}
		}
	}
	return sig
}

type doorFile struct {
	Format  string      `json:"format"`
	NgramN  int         `json:"ngram_n"`
	NumPerm int         `json:"num_perm"`
	Seed    uint64      `json:"seed"`
	Digest  string      `json:"digest"`
	Entries []doorEntry `json:"entries"`
}

type doorEntry struct {
	Key       string   `json:"key"`
	Ngrams    uint64   `json:"n_ngrams"`
	Signature []string `json:"signature"`
}

func doorDigest(seed uint64, entries []doorEntry, sigs [][]uint64) string {
	var b strings.Builder
	fmt.Fprintf(&b, "%s|%d|%d|%d\x1d", DoorFormat, DoorNgramN, DoorNumPerm, seed)
	for i, e := range entries {
		parts := make([]string, len(sigs[i]))
		for j, v := range sigs[i] {
			parts[j] = fmt.Sprintf("%016x", v)
		}
		fmt.Fprintf(&b, "%s\x1f%d\x1f%s\x1e", e.Key, e.Ngrams, strings.Join(parts, ","))
	}
	sum := sha256.Sum256([]byte(b.String()))
	return hex.EncodeToString(sum[:])
}

// ExportDoorFingerprints writes a qd-posting-heldout.v1 document. Postings
// with fewer than DoorNgramN words, exceeding DoorMaxPostingBytes, or
// containing unassigned Unicode code points are skipped and returned in
// skipped. An empty input list, an empty key, or zero remaining signable
// postings is an error and writes nothing.
func ExportDoorFingerprints(postings []DoorPosting, seed uint64) ([]byte, []DoorSkip, error) {
	if len(postings) == 0 {
		return nil, nil, fmt.Errorf("eval: no held-out posting to fingerprint")
	}
	family := newDoorMinhashFamily(seed)
	entries := make([]doorEntry, 0, len(postings))
	sigs := make([][]uint64, 0, len(postings))
	var skipped []DoorSkip
	for _, p := range postings {
		if strings.TrimSpace(p.Key) == "" {
			return nil, nil, fmt.Errorf("eval: a held-out posting has an empty key")
		}
		grams, err := wordGrams(p.Text)
		if err != nil {
			skipped = append(skipped, DoorSkip{Key: p.Key, Reason: err.Error()})
			continue
		}
		if len(grams) == 0 {
			skipped = append(skipped, DoorSkip{Key: p.Key, Reason: fmt.Sprintf("fewer than %d words", DoorNgramN)})
			continue
		}
		sig := family.signature(grams)
		hexSig := make([]string, len(sig))
		for i, v := range sig {
			hexSig[i] = fmt.Sprintf("%016x", v)
		}
		entries = append(entries, doorEntry{Key: p.Key, Ngrams: uint64(len(grams)), Signature: hexSig})
		sigs = append(sigs, sig)
	}
	if len(entries) == 0 {
		return nil, skipped, fmt.Errorf("eval: no signable held-out posting (%d skipped)", len(skipped))
	}
	doc := doorFile{
		Format:  DoorFormat,
		NgramN:  DoorNgramN,
		NumPerm: DoorNumPerm,
		Seed:    seed,
		Digest:  doorDigest(seed, entries, sigs),
		Entries: entries,
	}
	raw, err := json.Marshal(doc)
	if err != nil {
		return nil, skipped, err
	}
	raw = append(raw, '\n')
	return raw, skipped, nil
}

// WriteDoorExport replaces path with a fingerprint document.
func WriteDoorExport(path string, data []byte) error {
	return atomicfile.Write(path, data)
}

// ExportLabelledFingerprints signs the labelled postings' text. Missing text
// and unsignable postings (short, over 1 MiB, or unassigned Unicode) are
// reported and left out. Zero signable postings is an error.
func ExportLabelledFingerprints(s *Store, ledgerText func(posting.Key) (string, bool), seed uint64) ([]byte, []posting.Key, []DoorSkip, error) {
	all, bad, err := s.Labels()
	if err != nil {
		return nil, nil, nil, err
	}
	if bad > 0 {
		return nil, nil, nil, fmt.Errorf("eval: %d malformed label lines; refusing to export a partial held-out set", bad)
	}
	keys := make([]posting.Key, 0, len(all))
	for k := range all {
		keys = append(keys, k)
	}
	slices.Sort(keys)
	var posts []DoorPosting
	var missing []posting.Key
	for _, k := range keys {
		text, ok := "", false
		if ledgerText != nil {
			text, ok = ledgerText(k)
		}
		if !ok || strings.TrimSpace(text) == "" {
			if h := all[k].TextSHA256; h != "" {
				if t, err := s.Text(h); err == nil {
					text, ok = t, true
				}
			}
		}
		if !ok || strings.TrimSpace(text) == "" {
			missing = append(missing, k)
			continue
		}
		posts = append(posts, DoorPosting{Key: string(k), Text: text})
	}
	if len(posts) == 0 {
		return nil, missing, nil, fmt.Errorf("eval: no held-out posting text to fingerprint")
	}
	raw, skipped, err := ExportDoorFingerprints(posts, seed)
	return raw, missing, skipped, err
}

// ExportLabelledFingerprintsLocked builds the fingerprint export from s and
// replaces path atomically under an exclusive flock beside path, matching
// ExportHeldoutLocked. If ExportLabelledFingerprints returns an error (such as
// zero signable postings), path is left untouched.
func ExportLabelledFingerprintsLocked(path string, s *Store, ledgerText func(posting.Key) (string, bool), seed uint64) (int, []posting.Key, []DoorSkip, error) {
	target, err := atomicfile.ResolveLeaf(path)
	if err != nil {
		return 0, nil, nil, fmt.Errorf("eval: export path: %w", err)
	}
	if err := os.MkdirAll(filepath.Dir(target), 0o700); err != nil {
		return 0, nil, nil, fmt.Errorf("eval: export dir: %w", err)
	}
	f, err := atomicfile.OpenFile(target+".lock", os.O_RDWR|os.O_CREATE, 0o600)
	if err != nil {
		return 0, nil, nil, fmt.Errorf("eval: open export lock: %w", err)
	}
	defer f.Close()
	deadline := time.Now().Add(exportLockWait)
	for {
		err := filelock.TryLock(f, true)
		if err == nil {
			break
		}
		if !errors.Is(err, filelock.ErrWouldBlock) {
			return 0, nil, nil, fmt.Errorf("eval: lock export: %w", err)
		}
		if !time.Now().Before(deadline) {
			return 0, nil, nil, ErrExportBusy
		}
		time.Sleep(lockRetry)
	}
	defer func() { _ = filelock.Unlock(f) }()
	raw, missing, skipped, err := ExportLabelledFingerprints(s, ledgerText, seed)
	if err != nil {
		return 0, missing, skipped, err
	}
	// The count is read back from what is written, so it cannot disagree
	// with the file.
	var doc struct {
		Entries []json.RawMessage `json:"entries"`
	}
	if err := json.Unmarshal(raw, &doc); err != nil {
		return 0, missing, skipped, fmt.Errorf("eval: fingerprint export is not readable back: %w", err)
	}
	if err := WriteDoorExport(target, raw); err != nil {
		return 0, missing, skipped, err
	}
	return len(doc.Entries), missing, skipped, nil
}
