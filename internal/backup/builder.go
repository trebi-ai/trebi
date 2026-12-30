package backup

import (
	"bytes"
	"encoding/hex"
	"encoding/json"
	"errors"
	"math"
	"slices"
	"strings"
	"time"

	"github.com/trebi-ai/trebi/internal/backup/format"
	"github.com/trebi-ai/trebi/internal/cloudlink"
)

// maxPacks is the most packs that one backup can name.
const maxPacks = 5000

// known is the place of a piece in the cloud.
type known struct {
	pack string
	len  int
}

// pack is one full pack.
type pack struct {
	id   string
	data []byte
	refs []format.PieceRef
}

// builder makes one backup from the pieces of a stream. It puts each new
// piece in a pack, and names the packs of the others.
type builder struct {
	codec *format.Codec
	known map[format.PieceID]known
	out   func(pack) error // gets each full pack

	open   *format.PackWriter
	openNo int
	packs  []string // the id of a pack at its number; the open one is empty
	number map[string]int
	placed map[format.PieceID]placed

	list     []byte // the piece list
	spans    []span
	stream   int64
	newBytes int64
	files    []format.FileRecord
}

type placed struct{ no, len int }

// span is one piece of the stream: its plain length, and what it uses in
// the cloud. A piece that the stream has again uses nothing.
type span struct {
	raw  int
	used int
}

func newBuilder(codec *format.Codec, k map[format.PieceID]known, out func(pack) error) *builder {
	return &builder{codec: codec, known: k, out: out, number: map[string]int{}, placed: map[format.PieceID]placed{}}
}

// entry is the moves.EntryFunc of the builder: it writes the file list.
func (b *builder) entry(name string, size, stored int64, mod time.Time, sum []byte) {
	b.files = append(b.files, format.FileRecord{Name: name, Size: size, Stream: stored, Mod: mod.UTC(), Hash: hex.EncodeToString(sum[:16])})
}

// add takes the next piece of the stream.
func (b *builder) add(plain []byte) error {
	id := b.codec.ID(plain)
	_, seen := b.placed[id]
	at, err := b.piece(id, plain)
	if err != nil {
		return err
	}
	b.list = format.AppendPieceRecord(b.list, id, len(plain), at.no)
	b.stream += int64(len(plain))
	z := span{raw: len(plain), used: at.len}
	if seen {
		z.used = 0
	}
	b.spans = append(b.spans, z)
	return nil
}

func (b *builder) piece(id format.PieceID, plain []byte) (placed, error) {
	if at, ok := b.placed[id]; ok {
		return at, nil
	}
	if k, ok := b.known[id]; ok {
		no, ok := b.number[k.pack]
		if !ok {
			no = len(b.packs)
			b.packs = append(b.packs, k.pack)
			b.number[k.pack] = no
		}
		b.placed[id] = placed{no, k.len}
		return b.placed[id], nil
	}
	ref, err := b.seal(id, plain)
	if err != nil {
		return placed{}, err
	}
	at := placed{b.openNo, ref.Len}
	b.placed[id] = at
	if b.open.Len() >= format.PackTarget {
		return at, b.closePack()
	}
	return at, nil
}

// seal puts a new piece in the open pack.
func (b *builder) seal(id format.PieceID, plain []byte) (format.PieceRef, error) {
	body, err := b.codec.Seal(id, plain)
	if err != nil {
		return format.PieceRef{}, err
	}
	if b.open == nil {
		b.open, b.openNo = b.codec.NewPack(), len(b.packs)
		b.packs = append(b.packs, "")
	}
	return b.open.Add(id, body, len(plain)), nil
}

func (b *builder) closePack() error {
	p := pack{refs: b.open.Refs()}
	var err error
	if p.id, p.data, err = b.open.Close(); err != nil {
		return err
	}
	b.packs[b.openNo] = p.id
	b.number[p.id] = b.openNo
	b.open = nil
	b.newBytes += int64(len(p.data))
	if len(b.packs) > maxPacks {
		return errors.New("the backup has too many parts")
	}
	return b.out(p)
}

// finish adds the two lists and the root, and closes the last pack.
func (b *builder) finish(root format.Root) (cloudlink.BackupRoot, error) {
	var lines bytes.Buffer
	enc := json.NewEncoder(&lines)
	enc.SetEscapeHTML(false)
	for _, f := range b.files {
		if err := enc.Encode(f); err != nil {
			return cloudlink.BackupRoot{}, err
		}
	}
	root.V, root.StreamBytes = 1, b.stream
	var err error
	if root.Pieces, err = b.addList(b.list); err != nil {
		return cloudlink.BackupRoot{}, err
	}
	if root.Files, err = b.addList(lines.Bytes()); err != nil {
		return cloudlink.BackupRoot{}, err
	}
	root.Packs = slices.Clone(b.packs)
	body, err := json.Marshal(root)
	if err != nil {
		return cloudlink.BackupRoot{}, err
	}
	id := b.codec.ID(body)
	ref, err := b.seal(id, body)
	if err != nil {
		return cloudlink.BackupRoot{}, err
	}
	b.placed[id] = placed{b.openNo, ref.Len}
	if err := b.closePack(); err != nil {
		return cloudlink.BackupRoot{}, err
	}
	return cloudlink.BackupRoot{Piece: id.String(), Pack: b.packs[b.openNo], Off: ref.Off, Len: ref.Len}, nil
}

func (b *builder) addList(list []byte) ([]format.PieceID, error) {
	ids := []format.PieceID{}
	err := b.codec.Cut(bytes.NewReader(list), func(plain []byte) error {
		id := b.codec.ID(plain)
		ids = append(ids, id)
		_, err := b.piece(id, plain)
		return err
	})
	return ids, err
}

// The paths of backup_sizes that are no folder: all files of the workspace,
// the history, and the files of the Trebi home.
const (
	sizeFiles   = ""
	sizeHistory = ":history"
	sizeOther   = ":other"
)

const sizeDepth = 3

type size struct {
	bytes, disk int64
	files       int
}

// setSizes are the sizes of one set by path.
type setSizes map[string]size

// stream is the size of the last stream of the set.
func (z setSizes) stream() int64 { return z[sizeFiles].disk + z[sizeHistory].disk + z[sizeOther].disk }

// stored is what the set uses in the cloud.
func (z setSizes) stored() int64 {
	return z[sizeFiles].bytes + z[sizeHistory].bytes + z[sizeOther].bytes
}

// sizes gives each file its share of the pieces that hold it.
func (b *builder) sizes(machine bool) setSizes {
	type sum struct {
		bytes float64
		size
	}
	sums := map[string]*sum{}
	i, left := 0, 0 // the piece at the start of the file, and its bytes that no file has yet
	if len(b.spans) > 0 {
		left = b.spans[0].raw
	}
	for _, f := range b.files {
		share := 0.0
		for need := f.Stream; need > 0 && i < len(b.spans); {
			n := min(need, int64(left))
			share += float64(b.spans[i].used) * float64(n) / float64(b.spans[i].raw)
			need -= n
			if left -= int(n); left == 0 {
				if i++; i < len(b.spans) {
					left = b.spans[i].raw
				}
			}
		}
		for _, p := range sizePaths(f.Name, machine) {
			if sums[p] == nil {
				sums[p] = &sum{}
			}
			sums[p].bytes += share
			sums[p].disk += f.Size
			if !strings.HasSuffix(f.Name, "/") {
				sums[p].files++
			}
		}
	}
	out := setSizes{}
	for p, z := range sums {
		z.size.bytes = int64(math.Round(z.bytes))
		out[p] = z.size
	}
	return out
}

// sizePaths names the rows of backup_sizes that a file counts in.
func sizePaths(name string, machine bool) []string {
	rel, inFolder := strings.CutPrefix(name, "workspace/")
	switch {
	case machine:
		return []string{sizeFiles}
	case strings.HasPrefix(name, "home/"):
		return []string{sizeOther}
	case !inFolder:
		return []string{sizeHistory}
	}
	out := []string{sizeFiles}
	dirs := strings.Split(rel, "/")
	dirs = dirs[:len(dirs)-1]
	for i := range min(len(dirs), sizeDepth) {
		out = append(out, strings.Join(dirs[:i+1], "/"))
		if dirs[i] == ".git" {
			break
		}
	}
	return out
}

// isLeftOut tells that p is one of the left out paths, or below one.
func isLeftOut(p string, left []string) bool {
	return slices.ContainsFunc(left, func(l string) bool { return p == l || strings.HasPrefix(p, l+"/") })
}
