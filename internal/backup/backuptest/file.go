package backuptest

import (
	"archive/tar"
	"bytes"
	"encoding/json"
	"io"
	"testing"

	"github.com/trebi-ai/trebi/internal/backup/format"
)

// WriteFile writes a .trebi-backup file whose stream holds only a manifest.
func WriteFile(t testing.TB, w io.Writer, key format.Key, root format.Root, manifest any) {
	t.Helper()
	must := func(err error) {
		if err != nil {
			t.Helper()
			t.Fatal(err)
		}
	}
	body, err := json.Marshal(manifest)
	must(err)
	var stream bytes.Buffer
	tw := tar.NewWriter(&stream)
	must(tw.WriteHeader(&tar.Header{Name: "manifest.json", Mode: 0o600, Size: int64(len(body))}))
	_, err = tw.Write(body)
	must(err)
	must(tw.Flush())
	files, err := json.Marshal(format.FileRecord{Name: "manifest.json", Size: int64(len(body)), Stream: int64(stream.Len())})
	must(err)
	must(tw.Close())

	codec, err := format.NewCodec(key)
	must(err)
	pack := codec.NewPack()
	add := func(plain []byte) format.PieceID {
		id := codec.ID(plain)
		sealed, err := codec.Seal(id, plain)
		must(err)
		pack.Add(id, sealed, len(plain))
		return id
	}
	root.V, root.StreamBytes, root.Packs = 1, int64(stream.Len()), []string{""}
	root.Pieces = []format.PieceID{add(format.AppendPieceRecord(nil, add(stream.Bytes()), stream.Len(), 0))}
	root.Files = []format.PieceID{add(files)}
	text, err := json.Marshal(root)
	must(err)
	id := add(text)
	_, data, err := pack.Close()
	must(err)
	out, err := format.NewFileWriter(w, key)
	must(err)
	must(out.Pack(data))
	must(out.Close(id))
}
