package format

import (
	"bytes"
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
)

// The sizes of a pack: a writer closes it at the target, and no pack is
// above the limit.
const (
	PackTarget = 8 << 20
	PackLimit  = 16 << 20
)

const (
	packMagic   = "TBP1"
	directoryAD = "directory"
)

// ErrBadPack is a pack whose directory does not open.
var ErrBadPack = errors.New("a pack of the backup is damaged")

// PieceRef is the place of a piece in its pack. Off counts from the start of
// the pack, Len is the locked length, and Raw the plain length.
type PieceRef struct {
	ID  PieceID `json:"id"`
	Off int     `json:"off"`
	Len int     `json:"len"`
	Raw int     `json:"raw"`
}

// PackID gives the id of the bytes of a pack.
func PackID(data []byte) string {
	sum := sha256.Sum256(data)
	return hex.EncodeToString(sum[:])
}

// PackWriter fills one pack in memory.
type PackWriter struct {
	codec *Codec
	buf   bytes.Buffer
	refs  []PieceRef
}

// NewPack starts an empty pack.
func (c *Codec) NewPack() *PackWriter {
	p := &PackWriter{codec: c}
	p.buf.WriteString(packMagic)
	return p
}

// Add puts a locked piece in the pack and gives its place. raw is the plain length.
func (p *PackWriter) Add(id PieceID, body []byte, raw int) PieceRef {
	ref := PieceRef{ID: id, Off: p.buf.Len(), Len: len(body), Raw: raw}
	p.buf.Write(body)
	p.refs = append(p.refs, ref)
	return ref
}

// Len is the size of the pack without its directory.
func (p *PackWriter) Len() int { return p.buf.Len() }

// Refs are the pieces of the pack in order.
func (p *PackWriter) Refs() []PieceRef { return p.refs }

// Close adds the directory and gives the id and the bytes of the pack.
func (p *PackWriter) Close() (id string, data []byte, err error) {
	list, err := json.Marshal(p.refs)
	if err != nil {
		return "", nil, err
	}
	dir, err := p.codec.lock(list, []byte(directoryAD))
	if err != nil {
		return "", nil, err
	}
	p.buf.Write(dir)
	p.buf.Write(binary.BigEndian.AppendUint32(nil, uint32(len(dir)))) //nolint:gosec // a pack is at most 16 MiB
	p.buf.WriteString(packMagic)
	if p.buf.Len() > PackLimit {
		return "", nil, fmt.Errorf("the pack has %d bytes, more than %d", p.buf.Len(), PackLimit)
	}
	data = p.buf.Bytes()
	return PackID(data), data, nil
}

// Directory reads the list of the pieces of a pack.
func (c *Codec) Directory(pack io.ReaderAt, size int64) ([]PieceRef, error) { //nolint:gocyclo // each check refuses one fault of the bytes
	const foot = 4 + len(packMagic)
	if size < int64(len(packMagic)+foot) || size > PackLimit {
		return nil, fmt.Errorf("%w: %d bytes", ErrBadPack, size)
	}
	head, tail := make([]byte, len(packMagic)), make([]byte, foot)
	if _, err := pack.ReadAt(head, 0); err != nil {
		return nil, err
	}
	if _, err := pack.ReadAt(tail, size-int64(foot)); err != nil && !errors.Is(err, io.EOF) {
		return nil, err
	}
	n := int64(binary.BigEndian.Uint32(tail))
	end := size - int64(foot) - n
	if string(head) != packMagic || string(tail[4:]) != packMagic || end < int64(len(packMagic)) {
		return nil, fmt.Errorf("%w: no directory", ErrBadPack)
	}
	dir := make([]byte, n)
	if _, err := pack.ReadAt(dir, end); err != nil {
		return nil, err
	}
	list, err := c.unlock(dir, []byte(directoryAD))
	if err != nil {
		return nil, fmt.Errorf("%w: %w", ErrBadPack, err)
	}
	var refs []PieceRef
	if err := json.Unmarshal(list, &refs); err != nil {
		return nil, fmt.Errorf("%w: %v", ErrBadPack, err)
	}
	for _, r := range refs {
		if r.Off < len(packMagic) || r.Len < 0 || int64(r.Off)+int64(r.Len) > end {
			return nil, fmt.Errorf("%w: a piece is outside of it", ErrBadPack)
		}
	}
	return refs, nil
}
