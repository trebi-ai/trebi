package apps

import (
	"bytes"
	"encoding/binary"
	"errors"
	"image"
	"image/color"
	"image/gif"
	"image/jpeg"
	"image/png"
	"io"

	"golang.org/x/image/draw"
	"golang.org/x/image/webp"
)

// ErrBadImage is a photo whose structure is broken.
var ErrBadImage = errors.New("this picture file is damaged")

// ImageInfo is the size of the stored pixels and the Orientation tag, 0 when there is none.
type ImageInfo struct {
	Width, Height int
	Orientation   int
	animated      bool // an animated WebP: no decoder reads it
}

const thumbQuality = 82

const pngMagic = "\x89PNG\r\n\x1a\n"

// CleanImage copies the picture src to dst with no metadata, and does not compress it again. A JPEG keeps its orientation. Errors: ErrBadImage, the read or write error.
func CleanImage(src io.ReadSeeker, dst io.Writer, mime string) (ImageInfo, error) {
	var info ImageInfo
	data, err := io.ReadAll(src)
	if err != nil {
		return info, err
	}
	var out []byte
	var config func(io.Reader) (image.Config, error)
	switch mime {
	case "image/jpeg":
		out, info.Orientation, err = cleanJPEG(data)
		config = jpeg.DecodeConfig
	case "image/png":
		out, err = cleanPNG(data)
		config = png.DecodeConfig
	case "image/webp":
		out, info.animated, err = cleanWebP(data)
		config = webp.DecodeConfig
	case "image/gif":
		out, err = cleanGIF(data)
		config = gif.DecodeConfig
	default:
		err = ErrBadImage
	}
	if err != nil {
		return info, err
	}
	c, err := config(bytes.NewReader(out))
	if err != nil {
		return info, ErrBadImage
	}
	info.Width, info.Height = c.Width, c.Height
	_, err = dst.Write(out)
	return info, err
}

// Thumbnails gives a turned JPEG copy for each size that is smaller than the long edge of the picture. A GIF gives its first frame. Errors: the decode error.
func Thumbnails(src io.Reader, info ImageInfo, sizes []int) (map[int][]byte, error) {
	out := map[int][]byte{}
	long := max(info.Width, info.Height)
	if info.animated || !anyBelow(sizes, long) {
		return out, nil
	}
	img, _, err := image.Decode(src) // the imports register the four formats
	if err != nil {
		return nil, err
	}
	b := img.Bounds()
	for _, size := range sizes {
		if size >= long {
			continue
		}
		small := image.NewRGBA(image.Rect(0, 0, max(1, b.Dx()*size/long), max(1, b.Dy()*size/long)))
		draw.Draw(small, small.Bounds(), image.NewUniform(color.White), image.Point{}, draw.Src) // JPEG has no clear pixels
		draw.CatmullRom.Scale(small, small.Bounds(), img, b, draw.Over, nil)
		var buf bytes.Buffer
		if err := jpeg.Encode(&buf, orient(small, info.Orientation), &jpeg.Options{Quality: thumbQuality}); err != nil {
			return nil, err
		}
		out[size] = buf.Bytes()
	}
	return out, nil
}

func anyBelow(sizes []int, long int) bool {
	for _, s := range sizes {
		if s < long {
			return true
		}
	}
	return false
}

// orient turns the picture as the Exif Orientation tag says.
func orient(src *image.RGBA, o int) *image.RGBA {
	if o < 2 || o > 8 {
		return src
	}
	w, h := src.Bounds().Dx(), src.Bounds().Dy()
	dw, dh := w, h
	if o >= 5 {
		dw, dh = h, w
	}
	dst := image.NewRGBA(image.Rect(0, 0, dw, dh))
	for y := range dh {
		for x := range dw {
			var sx, sy int
			switch o {
			case 2:
				sx, sy = w-1-x, y
			case 3:
				sx, sy = w-1-x, h-1-y
			case 4:
				sx, sy = x, h-1-y
			case 5:
				sx, sy = y, x
			case 6:
				sx, sy = y, h-1-x
			case 7:
				sx, sy = w-1-y, h-1-x
			case 8:
				sx, sy = w-1-y, x
			}
			dst.SetRGBA(x, y, src.RGBAAt(sx, sy))
		}
	}
	return dst
}

// cleanJPEG drops Exif, XMP, IPTC, comments, and each byte after the end marker: a phone can put a second picture or a video there, with its place.
func cleanJPEG(data []byte) ([]byte, int, error) { //nolint:funlen,gocyclo // one case for each segment
	if len(data) < 4 || data[0] != 0xFF || data[1] != 0xD8 {
		return nil, 0, ErrBadImage
	}
	out := []byte{0xFF, 0xD8}
	at, orientation := len(out), 0 // at is the place of the new Exif segment
	for i := 2; i+1 < len(data); {
		if data[i] != 0xFF {
			return nil, 0, ErrBadImage
		}
		marker := data[i+1]
		switch {
		case marker == 0xFF: // a fill byte
			i++
			continue
		case marker == 0xD9:
			out = append(out, 0xFF, 0xD9)
			if orientation > 0 {
				exif := []byte("\xFF\xE1\x00\x22Exif\x00\x00MM\x00\x2A\x00\x00\x00\x08\x00\x01\x01\x12\x00\x03\x00\x00\x00\x01\x00\x00\x00\x00\x00\x00\x00\x00")
				exif[29] = byte(orientation)
				out = append(out[:at], append(exif, out[at:]...)...)
			}
			return out, orientation, nil
		case marker == 0x01 || (marker >= 0xD0 && marker <= 0xD7):
			out = append(out, 0xFF, marker)
			i += 2
			continue
		}
		if i+4 > len(data) {
			break
		}
		end := i + 2 + int(binary.BigEndian.Uint16(data[i+2:]))
		if end < i+4 || end > len(data) {
			break
		}
		segment, body := data[i:end], data[i+4:end]
		i = end
		switch {
		case marker == 0xE1:
			if o := exifOrientation(body); o > 0 {
				orientation = o
			}
			continue
		case marker == 0xED || marker == 0xFE || (marker == 0xE2 && bytes.HasPrefix(body, []byte("MPF\x00"))):
			continue
		}
		out = append(out, segment...)
		if marker == 0xE0 && at == len(out)-len(segment) {
			at = len(out) // JFIF stays first
		}
		if marker != 0xDA {
			continue
		}
		// The picture data runs to the next marker that is not a stuffed byte or a restart.
		for end = i; end+1 < len(data); end++ {
			if next := data[end+1]; data[end] == 0xFF && next != 0x00 && next != 0xFF && (next < 0xD0 || next > 0xD7) {
				break
			}
		}
		out = append(out, data[i:end]...)
		i = end
	}
	return nil, 0, ErrBadImage
}

// exifOrientation reads tag 0x0112 of the first directory of an Exif segment, or 0.
func exifOrientation(body []byte) int {
	tiff, ok := bytes.CutPrefix(body, []byte("Exif\x00\x00"))
	if !ok || len(tiff) < 8 {
		return 0
	}
	var order binary.ByteOrder = binary.BigEndian
	if tiff[0] == 'I' {
		order = binary.LittleEndian
	}
	dir := int(order.Uint32(tiff[4:]))
	if dir < 8 || dir > len(tiff)-2 {
		return 0
	}
	for n, e := int(order.Uint16(tiff[dir:])), dir+2; n > 0 && e+12 <= len(tiff); n, e = n-1, e+12 {
		if order.Uint16(tiff[e:]) == 0x0112 {
			if v := int(order.Uint16(tiff[e+8:])); v >= 1 && v <= 8 {
				return v
			}
			return 0
		}
	}
	return 0
}

func cleanPNG(data []byte) ([]byte, error) {
	if !bytes.HasPrefix(data, []byte(pngMagic)) {
		return nil, ErrBadImage
	}
	out := []byte(pngMagic)
	for i := len(pngMagic); i+12 <= len(data); {
		n := int(binary.BigEndian.Uint32(data[i:]))
		if n < 0 || n > len(data)-i-12 {
			break
		}
		chunk, kind := data[i:i+12+n], string(data[i+4:i+8])
		i += len(chunk)
		switch kind {
		case "eXIf", "tEXt", "iTXt", "zTXt", "tIME":
			continue
		}
		out = append(out, chunk...)
		if kind == "IEND" {
			return out, nil
		}
	}
	return nil, ErrBadImage
}

func cleanWebP(data []byte) ([]byte, bool, error) {
	if len(data) < 12 || string(data[:4]) != "RIFF" || string(data[8:12]) != "WEBP" {
		return nil, false, ErrBadImage
	}
	end := 8 + int(binary.LittleEndian.Uint32(data[4:]))
	if end < 12 || end > len(data) {
		return nil, false, ErrBadImage
	}
	out := bytes.Clone(data[:12])
	animated, picture := false, false
	for i := 12; i < end; {
		if i+8 > end {
			return nil, false, ErrBadImage
		}
		kind, n := string(data[i:i+4]), int(binary.LittleEndian.Uint32(data[i+4:]))
		if n < 0 || n > end-i-8 {
			return nil, false, ErrBadImage
		}
		next := min(i+8+n+n%2, end)
		chunk := data[i:next]
		i = next
		switch kind {
		case "EXIF", "XMP ":
			continue
		case "VP8X":
			if n < 10 {
				return nil, false, ErrBadImage
			}
			chunk = bytes.Clone(chunk)
			chunk[8] &^= 0x08 | 0x04 // the Exif and XMP flags
			animated = chunk[8]&0x02 != 0
		case "VP8 ", "VP8L", "ANMF":
			picture = true
		}
		out = append(out, chunk...)
	}
	if !picture {
		return nil, false, ErrBadImage
	}
	binary.LittleEndian.PutUint32(out[4:], uint32(len(out)-8)) //nolint:gosec // at most the size of the input
	return out, animated, nil
}

// cleanGIF drops the comments and each application block but the one of the loop.
func cleanGIF(data []byte) ([]byte, error) { //nolint:funlen,gocyclo // one case for each block
	if len(data) < 13 || (string(data[:6]) != "GIF87a" && string(data[:6]) != "GIF89a") {
		return nil, ErrBadImage
	}
	i := 13
	if flags := data[10]; flags&0x80 != 0 {
		i += 3 << (flags&7 + 1)
	}
	if i > len(data) {
		return nil, ErrBadImage
	}
	out := bytes.Clone(data[:i])
	// blocks gives the end of a chain of sub-blocks, or 0.
	blocks := func(j int) int {
		for j < len(data) {
			n := int(data[j])
			j += n + 1
			if n == 0 {
				return j
			}
		}
		return 0
	}
	for i < len(data) {
		start, end, drop := i, 0, false
		switch data[i] {
		case 0x3B:
			return append(out, 0x3B), nil
		case 0x21:
			if i+2 >= len(data) {
				return nil, ErrBadImage
			}
			end = blocks(i + 2)
			switch data[i+1] {
			case 0xFE:
				drop = true
			case 0xFF:
				drop = !bytes.HasPrefix(data[i+2:], []byte("\x0bNETSCAPE2.0"))
			}
		case 0x2C:
			if i+10 >= len(data) {
				return nil, ErrBadImage
			}
			j := i + 10
			if flags := data[i+9]; flags&0x80 != 0 {
				j += 3 << (flags&7 + 1)
			}
			end = blocks(j + 1) // one byte of the code size
		}
		if end == 0 || end > len(data) {
			return nil, ErrBadImage
		}
		if !drop {
			out = append(out, data[start:end]...)
		}
		i = end
	}
	return nil, ErrBadImage
}
