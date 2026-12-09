package imaging

import (
	"bytes"
	"encoding/binary"
	"testing"
)

func TestExifContainers(t *testing.T) {
	for _, format := range []string{"jpeg", "png", "webp"} {
		for _, orientation := range []int{0, 1, 2, 6, 8, 9} {
			t.Run(format+string(rune('0'+orientation)), func(t *testing.T) {
				payload := orientationExif(orientation)
				// Include a camera Make tag in IFD0.
				payload[8] = 2
				payload = append(payload[:22], append([]byte{0x0f, 1, 2, 0, 4, 0, 0, 0, 'A', 'B', 'C', 0}, 0, 0, 0, 0)...)
				var b []byte
				switch format {
				case "jpeg":
					b = append([]byte{0xff, 0xd8}, metadataChunk(format, payload)...)
					b = append(b, 0xff, 0xd9)
				case "png":
					b = append([]byte("\x89PNG\r\n\x1a\n"), metadataChunk(format, payload)...)
				case "webp":
					b = append([]byte("RIFF\x00\x00\x00\x00WEBP"), []byte("VP8X\x0a\x00\x00\x00\x0c\x00\x00\x00\x00\x00\x00\x00\x00\x00")...)
					b = append(b, metadataChunk(format, payload)...)
					binary.LittleEndian.PutUint32(b[4:], uint32(len(b)-8))
				}
				entries, err := ReadExif(b)
				if err != nil || len(entries) != 2 {
					t.Fatalf("entries=%v err=%v", entries, err)
				}
				stripped, changed, err := StripExif(b)
				if err != nil || !changed {
					t.Fatalf("changed=%v err=%v", changed, err)
				}
				entries, err = ReadExif(stripped)
				want := 0
				if orientation >= 2 && orientation <= 8 {
					want = 1
				}
				if err != nil || len(entries) != want {
					t.Fatalf("entries=%v err=%v", entries, err)
				}
				_, changed, err = StripExif(stripped)
				if err != nil || changed {
					t.Fatalf("not idempotent: %v %v", changed, err)
				}
			})
		}
	}
}

func TestExifEmptyAndMalformed(t *testing.T) {
	for _, b := range [][]byte{nil, []byte("not an image"), {0xff, 0xd8, 0xff, 0xd9}} {
		out, changed, err := StripExif(b)
		if err != nil || changed || !bytes.Equal(out, b) {
			t.Fatal(changed, err)
		}
	}
	for _, b := range [][]byte{{0xff, 0xd8, 0xff, 0xe1, 0, 20}, []byte("\x89PNG\r\n\x1a\nBAD")} {
		if _, _, err := StripExif(b); err == nil {
			t.Fatal("expected malformed error")
		}
	}
	if _, err := ReadExif([]byte{0xff, 0xd8, 0xff, 0xe1, 0, 20}); err == nil {
		t.Fatal("expected malformed error")
	}
}

func TestStripUndecodableExif(t *testing.T) {
	for _, payload := range [][]byte{
		[]byte("garbage"),
		// Orientation stored as ASCII rather than a numeric TIFF value.
		{'I', 'I', 42, 0, 8, 0, 0, 0, 1, 0, 0x12, 1, 2, 0, 2, 0, 0, 0, 'x', 0, 0, 0, 0, 0, 0, 0},
	} {
		b := append([]byte{0xff, 0xd8}, metadataChunk("jpeg", payload)...)
		b = append(b, 0xff, 0xd9)
		out, changed, err := StripExif(b)
		if err != nil || !changed || !bytes.Equal(out, []byte{0xff, 0xd8, 0xff, 0xd9}) {
			t.Fatalf("StripExif(%x) = %x, %v, %v", payload, out, changed, err)
		}
	}
}

func TestStripRecoversOrientationFromCorruptExif(t *testing.T) {
	for _, byteOrder := range []struct {
		name  string
		order binary.ByteOrder
	}{
		{"II", binary.LittleEndian}, {"MM", binary.BigEndian},
	} {
		for _, orientation := range []uint16{0, 1, 2, 6, 8, 9} {
			t.Run(byteOrder.name+string(rune('0'+orientation)), func(t *testing.T) {
				order := byteOrder.order
				payload := make([]byte, 38)
				copy(payload, byteOrder.name)
				order.PutUint16(payload[2:], 42)
				order.PutUint32(payload[4:], 8)
				order.PutUint16(payload[8:], 2)
				order.PutUint16(payload[10:], 0x0112)
				order.PutUint16(payload[12:], 3)
				order.PutUint32(payload[14:], 1)
				order.PutUint16(payload[18:], orientation)
				// Exif sub-IFD pointer outside the payload makes the full decode fail.
				order.PutUint16(payload[22:], 0x8769)
				order.PutUint16(payload[24:], 4)
				order.PutUint32(payload[26:], 1)
				order.PutUint32(payload[30:], 1024)
				if _, err := decodeExif(payload); err == nil {
					t.Fatal("fixture must fail full EXIF decoding")
				}
				b := append([]byte{0xff, 0xd8}, metadataChunk("jpeg", payload)...)
				b = append(b, 0xff, 0xd9)
				out, changed, err := StripExif(b)
				if err != nil || !changed {
					t.Fatalf("changed=%v err=%v", changed, err)
				}
				want := []byte{0xff, 0xd8}
				if orientation >= 2 && orientation <= 8 {
					want = append(want, metadataChunk("jpeg", orientationExif(int(orientation)))...)
				}
				want = append(want, 0xff, 0xd9)
				if !bytes.Equal(out, want) {
					t.Fatalf("stripped=%x want=%x", out, want)
				}
			})
		}
	}
}

func TestIFD0OrientationBounds(t *testing.T) {
	valid := orientationExif(6)
	for n := 0; n < 22; n++ {
		if _, found := ifd0Orientation(valid[:n]); found {
			t.Fatalf("read truncated payload of length %d", n)
		}
	}
	for _, index := range []int{0, 2, 4, 5, 6, 7, 8, 10, 12, 14} {
		malformed := bytes.Clone(valid)
		malformed[index] = 0xff
		if _, found := ifd0Orientation(malformed); found {
			t.Fatalf("accepted invalid header/entry at %d", index)
		}
	}
	prefixed := append([]byte("Exif\x00\x00"), valid...)
	if value, found := ifd0Orientation(prefixed); !found || value != 6 {
		t.Fatalf("value=%d found=%v", value, found)
	}
}

func TestStripPreservesOtherMetadata(t *testing.T) {
	jpegSegment := func(marker byte, payload []byte) []byte {
		b := []byte{0xff, marker, 0, 0}
		binary.BigEndian.PutUint16(b[2:], uint16(len(payload)+2))
		return append(b, payload...)
	}
	jpegICC := jpegSegment(0xe2, []byte("ICC_PROFILE\x00profile"))
	jpegXMP := jpegSegment(0xe1, []byte("http://ns.adobe.com/xap/1.0/\x00private"))
	jpeg := append([]byte{0xff, 0xd8}, jpegICC...)
	jpeg = append(jpeg, jpegXMP...)
	// An additional metadata segment between scans must also be removed.
	scan := []byte{0xff, 0xda, 0, 2, 1, 2, 0xff, 0, 3, 0xff, 0xd0, 4}
	jpeg = append(jpeg, scan...)
	jpeg = append(jpeg, jpegXMP...)
	jpeg = append(jpeg, 0xff, 0xd9)
	out, changed, err := StripExif(jpeg)
	if err != nil || !changed || !bytes.Contains(out, jpegICC) || !bytes.Contains(out, scan) || bytes.Contains(out, []byte("private")) {
		t.Fatal(changed, err, out)
	}
	pngText := []byte{0, 0, 0, 5, 't', 'E', 'X', 't', 'a', 0, 'b', 'c', 'd', 0, 0, 0, 0}
	pngICC := []byte{0, 0, 0, 3, 'i', 'C', 'C', 'P', 1, 2, 3, 0, 0, 0, 0}
	png := append([]byte("\x89PNG\r\n\x1a\n"), pngText...)
	png = append(png, metadataChunk("png", orientationExif(1))...)
	png = append(png, pngICC...)
	xmp := []byte("XML:com.adobe.xmp\x00\x00\x00\x00\x00private")
	pngXMP := binary.BigEndian.AppendUint32(nil, uint32(len(xmp)))
	pngXMP = append(append(append(pngXMP, "iTXt"...), xmp...), 0, 0, 0, 0)
	png = append(png, pngXMP...)
	out, changed, err = StripExif(png)
	if err != nil || !changed || !bytes.Contains(out, pngText) || !bytes.Contains(out, pngICC) || bytes.Contains(out, []byte("private")) {
		t.Fatal(changed, err)
	}
	webpICC := []byte("ICCP\x03\x00\x00\x00abc\x00")
	webp := append([]byte("RIFF\x00\x00\x00\x00WEBPVP8X\x0a\x00\x00\x00\x2c\x00\x00\x00\x00\x00\x00\x00\x00\x00"), webpICC...)
	webp = append(webp, []byte("XMP \x03\x00\x00\x00abc\x00")...)
	webp = append(webp, metadataChunk("webp", orientationExif(1))...)
	binary.LittleEndian.PutUint32(webp[4:], uint32(len(webp)-8))
	out, changed, err = StripExif(webp)
	if err != nil || !changed || !bytes.Contains(out, webpICC) || out[20] != 0x20 || int(binary.LittleEndian.Uint32(out[4:])) != len(out)-8 {
		t.Fatal(changed, err, out)
	}
}
