package imaging

import (
	"bytes"
	"encoding/binary"
	"fmt"
	"hash/crc32"
	"sort"

	"github.com/rwcarlsen/goexif/exif"
	"github.com/rwcarlsen/goexif/tiff"
)

// ExifEntry is one decoded EXIF field.
type ExifEntry struct{ Tag, Value string }
type exifWalker []ExifEntry

func (w *exifWalker) Walk(name exif.FieldName, tag *tiff.Tag) error {
	*w = append(*w, ExifEntry{string(name), tag.String()})
	return nil
}

type metadataPart struct {
	start, end int
	kind       string
	payload    []byte
}

// metadataParts validates container boundaries without decoding image data.
func metadataParts(b []byte) (string, []metadataPart, error) {
	parts := []metadataPart{}
	bad := func() (string, []metadataPart, error) { return "", nil, fmt.Errorf("malformed image container") }
	if bytes.HasPrefix(b, []byte{0xff, 0xd8}) {
		for p := 2; p < len(b); {
			start := p
			if b[p] != 0xff {
				return bad()
			}
			for p < len(b) && b[p] == 0xff {
				p++
			}
			if p >= len(b) {
				return bad()
			}
			marker := b[p]
			p++
			if marker == 0xd9 {
				break
			}
			if marker == 0x01 || marker >= 0xd0 && marker <= 0xd7 {
				continue
			}
			if p+2 > len(b) {
				return bad()
			}
			n := int(binary.BigEndian.Uint16(b[p:]))
			if n < 2 || n > len(b)-p {
				return bad()
			}
			data := b[p+2 : p+n]
			kind := ""
			if marker == 0xe1 {
				if bytes.HasPrefix(data, []byte("Exif\x00\x00")) {
					kind = "EXIF"
					data = data[6:]
				} else if bytes.HasPrefix(data, []byte("http://ns.adobe.com/xap/1.0/\x00")) || bytes.HasPrefix(data, []byte("http://ns.adobe.com/xmp/extension/\x00")) {
					kind = "XMP"
				}
			}
			if kind != "" {
				parts = append(parts, metadataPart{start, p + n, kind, data})
			}
			p += n
			if marker == 0xda {
				for p < len(b) {
					if b[p] != 0xff {
						p++
						continue
					}
					q := p + 1
					for q < len(b) && b[q] == 0xff {
						q++
					}
					if q >= len(b) {
						return bad()
					}
					if b[q] == 0 || b[q] >= 0xd0 && b[q] <= 0xd7 {
						p = q + 1
						continue
					}
					break
				}
			}
		}
		return "jpeg", parts, nil
	}
	if bytes.HasPrefix(b, []byte("\x89PNG\r\n\x1a\n")) {
		for p := 8; p < len(b); {
			if len(b)-p < 12 {
				return bad()
			}
			n := uint64(binary.BigEndian.Uint32(b[p:]))
			if n > uint64(len(b)-p-12) {
				return bad()
			}
			end := p + 12 + int(n)
			switch payload := b[p+8 : end-4]; string(b[p+4 : p+8]) {
			case "eXIf":
				parts = append(parts, metadataPart{p, end, "EXIF", payload})
			case "iTXt":
				if bytes.HasPrefix(payload, []byte("XML:com.adobe.xmp\x00")) {
					parts = append(parts, metadataPart{p, end, "XMP", payload})
				}
			}
			p = end
		}
		return "png", parts, nil
	}
	if len(b) >= 12 && string(b[:4]) == "RIFF" && string(b[8:12]) == "WEBP" {
		if uint64(binary.LittleEndian.Uint32(b[4:]))+8 != uint64(len(b)) {
			return bad()
		}
		for p := 12; p < len(b); {
			if len(b)-p < 8 {
				return bad()
			}
			n := uint64(binary.LittleEndian.Uint32(b[p+4:]))
			padded := n + (n & 1)
			if padded > uint64(len(b)-p-8) {
				return bad()
			}
			end := p + 8 + int(padded)
			kind := string(b[p : p+4])
			if kind == "EXIF" || kind == "XMP " || kind == "VP8X" {
				parts = append(parts, metadataPart{p, end, kind, b[p+8 : p+8+int(n)]})
			}
			p = end
		}
		return "webp", parts, nil
	}
	return "", parts, nil
}

func decodeExif(b []byte) (*exif.Exif, error) {
	b = bytes.TrimPrefix(b, []byte("Exif\x00\x00"))
	x, err := exif.Decode(bytes.NewReader(b))
	if err != nil {
		return nil, fmt.Errorf("decoding EXIF: %w", err)
	}
	return x, nil
}

// ReadExif lists the EXIF fields of a JPEG, PNG or WebP file, sorted by tag
// then value. Other formats have none.
func ReadExif(b []byte) ([]ExifEntry, error) {
	_, parts, err := metadataParts(b)
	if err != nil {
		return nil, err
	}
	entries := exifWalker{}
	for _, part := range parts {
		if part.kind != "EXIF" {
			continue
		}
		x, err := decodeExif(part.payload)
		if err != nil {
			return nil, err
		}
		if err = x.Walk(&entries); err != nil {
			return nil, err
		}
	}
	sort.Slice(entries, func(i, j int) bool {
		if entries[i].Tag == entries[j].Tag {
			return entries[i].Value < entries[j].Value
		}
		return entries[i].Tag < entries[j].Tag
	})
	return []ExifEntry(entries), nil
}
func ifd0Orientation(b []byte) (int, bool) {
	b = bytes.TrimPrefix(b, []byte("Exif\x00\x00"))
	if len(b) < 8 {
		return 0, false
	}
	var order binary.ByteOrder
	switch string(b[:2]) {
	case "II":
		order = binary.LittleEndian
	case "MM":
		order = binary.BigEndian
	default:
		return 0, false
	}
	if order.Uint16(b[2:4]) != 42 {
		return 0, false
	}
	offset := uint64(order.Uint32(b[4:8]))
	if offset < 8 || offset+2 > uint64(len(b)) {
		return 0, false
	}
	count := order.Uint16(b[offset : offset+2])
	if offset+2+uint64(count)*12+4 > uint64(len(b)) {
		return 0, false
	}
	for i := uint64(0); i < uint64(count); i++ {
		start := offset + 2 + i*12
		entry := b[start : start+12]
		if order.Uint16(entry[:2]) == 0x0112 && order.Uint16(entry[2:4]) == 3 && order.Uint32(entry[4:8]) == 1 {
			return int(order.Uint16(entry[8:10])), true
		}
	}
	return 0, false
}

func orientationExif(value int) []byte {
	b := []byte{'I', 'I', 42, 0, 8, 0, 0, 0, 1, 0, 0x12, 1, 3, 0, 1, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0}
	binary.LittleEndian.PutUint16(b[18:], uint16(value))
	return b
}
func metadataChunk(format string, payload []byte) []byte {
	switch format {
	case "jpeg":
		b := append([]byte{0xff, 0xe1, 0, 0}, []byte("Exif\x00\x00")...)
		b = append(b, payload...)
		binary.BigEndian.PutUint16(b[2:], uint16(len(b)-2))
		return b
	case "png":
		b := make([]byte, 8)
		binary.BigEndian.PutUint32(b, uint32(len(payload)))
		copy(b[4:], "eXIf")
		b = append(b, payload...)
		return binary.BigEndian.AppendUint32(b, crc32.ChecksumIEEE(b[4:]))
	default:
		b := append([]byte("EXIF"), 0, 0, 0, 0)
		binary.LittleEndian.PutUint32(b[4:], uint32(len(payload)))
		b = append(b, payload...)
		if len(payload)%2 != 0 {
			b = append(b, 0)
		}
		return b
	}
}

// StripExif removes EXIF and XMP metadata from a JPEG, PNG or WebP file
// without re-encoding pixels, keeping only a non-default orientation. Other
// metadata such as ICC profiles stays; other formats are returned unchanged.
// The bool reports whether anything was removed.
func StripExif(b []byte) ([]byte, bool, error) {
	format, parts, err := metadataParts(b)
	if err != nil {
		return nil, false, err
	}
	replacements := map[int][]byte{}
	hasOrientation := false
	for _, part := range parts {
		if part.kind == "VP8X" {
			continue
		}
		var replacement []byte
		if part.kind == "EXIF" {
			value, found := 1, false
			x, err := decodeExif(part.payload)
			if err != nil {
				value, found = ifd0Orientation(part.payload)
			} else if tag, err := x.Get(exif.Orientation); err == nil {
				value, err = tag.Int(0)
				found = err == nil
			}
			if found && value >= 2 && value <= 8 && !hasOrientation {
				replacement = metadataChunk(format, orientationExif(value))
				hasOrientation = true
			}
		}
		replacements[part.start] = replacement
	}
	if len(replacements) == 0 {
		return b, false, nil
	}
	out := make([]byte, 0, len(b))
	pos := 0
	for _, part := range parts {
		replacement, ok := replacements[part.start]
		if !ok {
			continue
		}
		out = append(out, b[pos:part.start]...)
		out = append(out, replacement...)
		pos = part.end
	}
	out = append(out, b[pos:]...)
	if format == "webp" {
		binary.LittleEndian.PutUint32(out[4:], uint32(len(out)-8))
		_, updated, _ := metadataParts(out)
		for _, part := range updated {
			if part.kind == "VP8X" {
				if len(part.payload) != 10 {
					return nil, false, fmt.Errorf("invalid VP8X chunk")
				}
				out[part.start+8] &= ^byte(0x0c)
				if hasOrientation {
					out[part.start+8] |= 0x08
				}
			}
		}
	}
	return out, !bytes.Equal(out, b), nil
}
