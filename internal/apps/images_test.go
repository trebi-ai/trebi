package apps

import (
	"bytes"
	"encoding/binary"
	"errors"
	"hash/crc32"
	"image"
	"image/color"
	"image/gif"
	"image/jpeg"
	"image/png"
	"testing"
)

func TestCleanImageJPEGDropsGPS(t *testing.T) {
	in := testJPEG(t, 40, 30)
	out, info := clean(t, in, "image/jpeg")
	if info.Orientation != 6 || info.Width != 40 || info.Height != 30 || bytes.Contains(out, []byte("a comment")) {
		t.Fatalf("%+v", info)
	}
	if _, again := clean(t, out, "image/jpeg"); again.Orientation != 6 {
		t.Fatalf("the orientation is lost: %+v", again)
	}
	// The picture data is the same: no new compression.
	scan := func(b []byte) []byte {
		return b[bytes.Index(b, []byte{0xFF, 0xDA}) : bytes.LastIndex(b, []byte{0xFF, 0xD9})+2]
	}
	if !bytes.Equal(scan(in), scan(out)) || !bytes.HasSuffix(out, []byte{0xFF, 0xD9}) {
		t.Fatal("the picture data changed")
	}
}

func TestCleanImagePNG(t *testing.T) {
	out, _ := clean(t, testPNG(t, 40, 30), "image/png")
	if _, err := png.Decode(bytes.NewReader(out)); err != nil {
		t.Fatal(err)
	}
}

func TestCleanImageWebP(t *testing.T) {
	out, info := clean(t, testWebP(), "image/webp")
	if info.Width != 1 || out[20]&0x0c != 0 || int(binary.LittleEndian.Uint32(out[4:])) != len(out)-8 {
		t.Fatalf("%+v %q", info, out)
	}
	if thumbs, err := Thumbnails(bytes.NewReader(out), info, thumbSizes); err != nil || len(thumbs) != 0 {
		t.Fatal(thumbs, err)
	}
}

func TestCleanImageGIFKeepsLoop(t *testing.T) {
	var buf bytes.Buffer
	frame := image.NewPaletted(image.Rect(0, 0, 4, 4), color.Palette{color.Black, color.White})
	if err := gif.EncodeAll(&buf, &gif.GIF{Image: []*image.Paletted{frame, frame}, Delay: []int{1, 1}}); err != nil {
		t.Fatal(err)
	}
	in := append(append([]byte{}, buf.Bytes()[:buf.Len()-1]...), "\x21\xFE\x0bGPSLatitude\x00\x3B"...)
	out, _ := clean(t, in, "image/gif")
	got, err := gif.DecodeAll(bytes.NewReader(out))
	if err != nil || len(got.Image) != 2 || !bytes.Contains(out, []byte("NETSCAPE2.0")) {
		t.Fatal(err)
	}
}

func TestCleanImageBroken(t *testing.T) {
	data := testJPEG(t, 40, 30)
	for _, cut := range []int{3, 40, len(data) / 2} {
		if _, err := CleanImage(bytes.NewReader(data[:cut]), &bytes.Buffer{}, "image/jpeg"); !errors.Is(err, ErrBadImage) {
			t.Errorf("cut at %d: %v", cut, err)
		}
	}
}

func TestThumbnails(t *testing.T) {
	for _, c := range []struct {
		w, h int
		want map[int]image.Point
	}{
		{4000, 3000, map[int]image.Point{256: {X: 192, Y: 256}, 1024: {X: 768, Y: 1024}}}, // turned
		{200, 100, map[int]image.Point{}},
	} {
		out, info := clean(t, testJPEG(t, c.w, c.h), "image/jpeg")
		thumbs, err := Thumbnails(bytes.NewReader(out), info, thumbSizes)
		if err != nil || len(thumbs) != len(c.want) {
			t.Fatal(len(thumbs), err)
		}
		for size, want := range c.want {
			got, err := jpeg.DecodeConfig(bytes.NewReader(thumbs[size]))
			if err != nil || got.Width != want.X || got.Height != want.Y {
				t.Errorf("%d: %dx%d, want %v (%v)", size, got.Width, got.Height, want, err)
			}
		}
	}
}

func testImage(w, h int) *image.RGBA {
	img := image.NewRGBA(image.Rect(0, 0, w, h))
	for x := range w {
		img.Set(x, h/2, color.RGBA{R: 200, A: 255})
	}
	return img
}

// testJPEG is a JPEG with a GPS text in Exif, Orientation 6, XMP, a comment, and bytes after its end.
func testJPEG(t *testing.T, w, h int) []byte {
	t.Helper()
	var buf bytes.Buffer
	if err := jpeg.Encode(&buf, testImage(w, h), nil); err != nil {
		t.Fatal(err)
	}
	segment := func(marker byte, body string) []byte {
		return append(binary.BigEndian.AppendUint16([]byte{0xFF, marker}, uint16(len(body)+2)), body...)
	}
	exif := "Exif\x00\x00II\x2A\x00\x08\x00\x00\x00\x01\x00\x12\x01\x03\x00\x01\x00\x00\x00\x06\x00\x00\x00\x00\x00\x00\x00GPSLatitude"
	out := []byte{0xFF, 0xD8}
	out = append(out, segment(0xE1, exif)...)
	out = append(out, segment(0xE1, "http://ns.adobe.com/xap/1.0/\x00<GPSLatitude/>")...)
	out = append(out, segment(0xFE, "a comment")...)
	out = append(out, buf.Bytes()[2:]...)
	return append(out, "GPSLatitude video"...)
}

func pngChunk(kind, body string) []byte {
	out := binary.BigEndian.AppendUint32(nil, uint32(len(body)))
	out = append(out, kind+body...)
	return binary.BigEndian.AppendUint32(out, crc32.ChecksumIEEE([]byte(kind+body)))
}

func testPNG(t *testing.T, w, h int) []byte {
	t.Helper()
	var buf bytes.Buffer
	if err := png.Encode(&buf, testImage(w, h)); err != nil {
		t.Fatal(err)
	}
	// After the signature and IHDR.
	out := append([]byte{}, buf.Bytes()[:33]...)
	out = append(out, pngChunk("eXIf", "GPSLatitude")...)
	out = append(out, pngChunk("tEXt", "Comment\x00GPSLatitude")...)
	return append(out, buf.Bytes()[33:]...)
}

func testWebP() []byte {
	chunk := func(kind, body string) []byte {
		out := binary.LittleEndian.AppendUint32([]byte(kind), uint32(len(body)))
		out = append(out, body...)
		if len(body)%2 == 1 {
			out = append(out, 0)
		}
		return out
	}
	body := []byte("WEBP")
	body = append(body, chunk("VP8X", "\x0c\x00\x00\x00\x00\x00\x00\x00\x00\x00")...)
	body = append(body, chunk("VP8L", "\x2f\x00\x00\x00\x10\x07\x10\x11\x11\x88\x88\xfe\x07")...)
	body = append(body, chunk("EXIF", "GPSLatitude")...)
	body = append(body, chunk("XMP ", "GPSLatitude")...)
	return append(binary.LittleEndian.AppendUint32([]byte("RIFF"), uint32(len(body))), body...)
}

func clean(t *testing.T, data []byte, mime string) ([]byte, ImageInfo) {
	t.Helper()
	var out bytes.Buffer
	info, err := CleanImage(bytes.NewReader(data), &out, mime)
	if err != nil {
		t.Fatal(err)
	}
	if bytes.Contains(out.Bytes(), []byte("GPSLatitude")) {
		t.Fatalf("%s keeps the place", mime)
	}
	return out.Bytes(), info
}
