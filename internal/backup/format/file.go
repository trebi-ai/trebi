package format

import (
	"encoding/base64"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"time"
)

const fileMagic = "TBF1"

// Errors of a backup file.
var (
	ErrNotBackup = errors.New("this is not a Trebi backup file")
	ErrOtherKey  = errors.New("another recovery key made this backup")
)

// Root is the first piece that a restore reads. Pieces and Files are the
// pieces of the two lists. A record of the piece list names a pack by its
// place in Packs. The pack that holds the root has the empty text there,
// because its id depends on the root.
type Root struct {
	V           int       `json:"v"`
	Set         string    `json:"set"`
	Kind        string    `json:"kind"`
	Name        string    `json:"name"`
	Machine     string    `json:"machine"`
	TakenAt     time.Time `json:"taken_at"`
	StreamBytes int64     `json:"stream_bytes"`
	Pieces      []PieceID `json:"pieces"`
	Files       []PieceID `json:"files"`
	Packs       []string  `json:"packs"`
	LeftOut     []string  `json:"left_out"`
}

// PieceRecordSize is the size of one record of the piece list.
const PieceRecordSize = len(PieceID{}) + 8

// AppendPieceRecord adds the record of one piece of the stream to the piece list.
func AppendPieceRecord(b []byte, id PieceID, raw, pack int) []byte {
	b = append(b, id[:]...)
	b = binary.BigEndian.AppendUint32(b, uint32(raw))     //nolint:gosec // a piece is at most 4 MiB
	return binary.BigEndian.AppendUint32(b, uint32(pack)) //nolint:gosec // a backup has at most 5,000 packs
}

// ParsePieceRecord reads one record of the piece list.
func ParsePieceRecord(b []byte) (id PieceID, raw, pack int, err error) {
	if len(b) != PieceRecordSize {
		return id, 0, 0, fmt.Errorf("%w: a record of the piece list has %d bytes", ErrBadPiece, len(b))
	}
	n := copy(id[:], b)
	return id, int(binary.BigEndian.Uint32(b[n:])), int(binary.BigEndian.Uint32(b[n+4:])), nil
}

// FileRecord is one line of the file list. The name of a folder ends with "/".
// Size is the size of the file, Stream its bytes in the stream with header and
// padding, and Hash the first 16 bytes of the SHA-256 of its content.
type FileRecord struct {
	Name   string    `json:"n"`
	Size   int64     `json:"z"`
	Stream int64     `json:"s"`
	Mod    time.Time `json:"t"`
	Hash   string    `json:"h"`
}

// FileWriter writes a .trebi-backup file.
type FileWriter struct{ w io.Writer }

// NewFileWriter starts the file with the check of the key.
func NewFileWriter(w io.Writer, k Key) (*FileWriter, error) {
	check, err := hex.DecodeString(k.Check())
	if err != nil {
		return nil, err
	}
	f := &FileWriter{w: w}
	return f, f.write(append([]byte(fileMagic), check...))
}

// Pack adds the bytes of a pack.
func (f *FileWriter) Pack(data []byte) error {
	if err := f.write(binary.BigEndian.AppendUint64(nil, uint64(len(data)))); err != nil {
		return err
	}
	return f.write(data)
}

// Close ends the file with the id of the root piece. It does not close the writer below.
func (f *FileWriter) Close(root PieceID) error {
	return f.write(append(make([]byte, 8), root[:]...))
}

func (f *FileWriter) write(b []byte) error {
	_, err := f.w.Write(b)
	return err
}

// FileReader reads the pieces of a .trebi-backup file.
type FileReader struct {
	r     io.ReaderAt
	codec *Codec
	root  PieceID
	at    map[PieceID]place
}

type place struct {
	off int64
	len int
}

// OpenFile checks the key and reads the directory of each pack.
func OpenFile(r io.ReaderAt, size int64, k Key) (*FileReader, error) {
	check, err := hex.DecodeString(k.Check())
	if err != nil {
		return nil, err
	}
	head := make([]byte, len(fileMagic)+len(check))
	if _, err := r.ReadAt(head, 0); err != nil || string(head[:len(fileMagic)]) != fileMagic {
		return nil, ErrNotBackup
	}
	if string(head[len(fileMagic):]) != string(check) {
		return nil, ErrOtherKey
	}
	codec, err := NewCodec(k)
	if err != nil {
		return nil, err
	}
	f := &FileReader{r: r, codec: codec, at: map[PieceID]place{}}
	for off := int64(len(head)); ; {
		var b [8]byte
		if _, err := r.ReadAt(b[:], off); err != nil {
			return nil, fmt.Errorf("%w: the file has no end", ErrNotBackup)
		}
		off += int64(len(b))
		n := binary.BigEndian.Uint64(b[:])
		if n == 0 {
			if got, err := r.ReadAt(f.root[:], off); got != len(f.root) {
				return nil, fmt.Errorf("%w: the file has no end: %v", ErrNotBackup, err)
			}
			return f, nil
		}
		if n > PackLimit || off+int64(n) > size {
			return nil, fmt.Errorf("%w: a pack is outside of the file", ErrNotBackup)
		}
		refs, err := codec.Directory(io.NewSectionReader(r, off, int64(n)), int64(n))
		if err != nil {
			return nil, err
		}
		for _, ref := range refs {
			f.at[ref.ID] = place{off: off + int64(ref.Off), len: ref.Len}
		}
		off += int64(n)
	}
}

// Root is the id of the root piece.
func (f *FileReader) Root() PieceID { return f.root }

// Piece reads and opens one piece.
func (f *FileReader) Piece(id PieceID) ([]byte, error) {
	p, ok := f.at[id]
	if !ok {
		return nil, fmt.Errorf("%w: %s is not in the file", ErrBadPiece, id)
	}
	body := make([]byte, p.len)
	if _, err := f.r.ReadAt(body, p.off); err != nil {
		return nil, err
	}
	return f.codec.Open(id, body)
}

const labelAD = "label"

// Label is what a list of backups shows of a set. The cloud holds it locked.
type Label struct {
	Name   string `json:"name"`
	Agents int    `json:"agents"`
	Jobs   int    `json:"jobs"`
}

// SealLabel locks a label as base64 text of at most 1 KiB.
func (c *Codec) SealLabel(l Label) (string, error) {
	if r := []rune(l.Name); len(r) > 100 {
		l.Name = string(r[:100])
	}
	b, err := json.Marshal(l)
	if err != nil {
		return "", err
	}
	body, err := c.lock(b, []byte(labelAD))
	return base64.StdEncoding.EncodeToString(body), err
}

// OpenLabel reads a locked label.
func (c *Codec) OpenLabel(s string) (l Label, err error) {
	body, err := base64.StdEncoding.DecodeString(s)
	if err != nil {
		return l, fmt.Errorf("%w: %v", ErrBadPiece, err)
	}
	b, err := c.unlock(body, []byte(labelAD))
	if err != nil {
		return l, err
	}
	return l, json.Unmarshal(b, &l)
}
