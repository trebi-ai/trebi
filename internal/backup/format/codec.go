package format

import (
	"crypto/cipher"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"errors"
	"fmt"
	"io"

	"github.com/klauspost/compress/zstd"
	"golang.org/x/crypto/chacha20poly1305"
)

// The sizes of a piece. A change of these values makes each piece of the
// next backup new.
const (
	pieceMin    = 256 << 10
	pieceNormal = 1 << 20
	pieceMax    = 4 << 20
)

// The bits that a cut needs before and after the normal size. The easier
// rule after it keeps the sizes near the average.
const (
	cutBitsBefore = 22
	cutBitsAfter  = 18
)

// ErrBadPiece is a piece that does not open: wrong bytes, a wrong id, or
// another key.
var ErrBadPiece = errors.New("a piece of the backup does not open")

// PieceID is the keyed hash of the plain bytes of a piece.
type PieceID [sha256.Size]byte

func (id PieceID) String() string { return hex.EncodeToString(id[:]) }

// MarshalText gives the hex text.
func (id PieceID) MarshalText() ([]byte, error) { return []byte(id.String()), nil }

// UnmarshalText reads the hex text.
func (id *PieceID) UnmarshalText(b []byte) error {
	raw, err := hex.DecodeString(string(b))
	if err != nil || len(raw) != len(id) {
		return fmt.Errorf("piece id %q is not valid", b)
	}
	copy(id[:], raw)
	return nil
}

// Codec cuts, names, locks and opens the pieces of one key. It is safe for
// concurrent use.
type Codec struct {
	idKey []byte
	aead  cipher.AEAD
	table [256]uint64
	enc   *zstd.Encoder
	dec   *zstd.Decoder
}

// NewCodec makes the codec of a key.
func NewCodec(k Key) (*Codec, error) {
	c := &Codec{}
	var err error
	if c.idKey, err = k.derive("piece-id", 32); err != nil {
		return nil, err
	}
	lock, err := k.derive("encrypt", chacha20poly1305.KeySize)
	if err != nil {
		return nil, err
	}
	if c.aead, err = chacha20poly1305.NewX(lock); err != nil {
		return nil, err
	}
	table, err := k.derive("cut-table", 8*len(c.table))
	if err != nil {
		return nil, err
	}
	for i := range c.table {
		c.table[i] = binary.BigEndian.Uint64(table[8*i:])
	}
	if c.enc, err = zstd.NewWriter(nil); err != nil {
		return nil, err
	}
	c.dec, err = zstd.NewReader(nil, zstd.WithDecoderMaxMemory(PackLimit))
	return c, err
}

// ID gives the id of a piece.
func (c *Codec) ID(plain []byte) PieceID {
	h := hmac.New(sha256.New, c.idKey)
	h.Write(plain)
	return PieceID(h.Sum(nil))
}

// Seal compresses and locks a piece.
func (c *Codec) Seal(id PieceID, plain []byte) ([]byte, error) { return c.lock(plain, id[:]) }

// Open unlocks a piece and checks that its bytes give the id.
func (c *Codec) Open(id PieceID, body []byte) ([]byte, error) {
	plain, err := c.unlock(body, id[:])
	if err != nil {
		return nil, err
	}
	if got := c.ID(plain); !hmac.Equal(got[:], id[:]) {
		return nil, fmt.Errorf("%w: the id is not of these bytes", ErrBadPiece)
	}
	return plain, nil
}

// Cut reads r to its end and gives its pieces in order. The content sets the
// cuts, so a change moves only the cuts near it. plain is valid during fn.
func (c *Codec) Cut(r io.Reader, fn func(plain []byte) error) error {
	buf := make([]byte, 4*pieceMax)
	start, end, eof := 0, 0, false
	for {
		if !eof && end-start < pieceMax {
			end = copy(buf, buf[start:end])
			start = 0
			n, err := io.ReadFull(r, buf[end:])
			end += n
			switch {
			case errors.Is(err, io.EOF), errors.Is(err, io.ErrUnexpectedEOF):
				eof = true
			case err != nil:
				return err
			}
		}
		if start == end {
			return nil
		}
		n := c.next(buf[start:end])
		if err := fn(buf[start : start+n]); err != nil {
			return err
		}
		start += n
	}
}

// next gives the length of the first piece of b.
func (c *Codec) next(b []byte) int {
	b = b[:min(len(b), pieceMax)]
	var h uint64
	for i := pieceMin; i < len(b); i++ {
		h = h<<1 + c.table[b[i]]
		bits := cutBitsBefore
		if i >= pieceNormal {
			bits = cutBitsAfter
		}
		if h>>(64-bits) == 0 {
			return i + 1
		}
	}
	return len(b)
}

func (c *Codec) lock(plain, ad []byte) ([]byte, error) {
	nonce := make([]byte, chacha20poly1305.NonceSizeX, chacha20poly1305.NonceSizeX+len(plain)/2+chacha20poly1305.Overhead)
	if _, err := rand.Read(nonce); err != nil {
		return nil, err
	}
	return c.aead.Seal(nonce, nonce, c.enc.EncodeAll(plain, nil), ad), nil
}

func (c *Codec) unlock(body, ad []byte) ([]byte, error) {
	if len(body) < chacha20poly1305.NonceSizeX {
		return nil, fmt.Errorf("%w: too short", ErrBadPiece)
	}
	nonce, body := body[:chacha20poly1305.NonceSizeX], body[chacha20poly1305.NonceSizeX:]
	packed, err := c.aead.Open(nil, nonce, body, ad)
	if err != nil {
		return nil, fmt.Errorf("%w: %v", ErrBadPiece, err)
	}
	plain, err := c.dec.DecodeAll(packed, nil)
	if err != nil {
		return nil, fmt.Errorf("%w: %v", ErrBadPiece, err)
	}
	return plain, nil
}
