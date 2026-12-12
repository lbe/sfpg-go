package thumbnail

// gifTrailer is the byte that ends a GIF.
const gifTrailer = 0x3b

// gifHeaderBytes is the size of a GIF's signature and logical screen
// descriptor.
const gifHeaderBytes = 13

type gifScanState uint8

const (
	gifAtHeader      gifScanState = iota // the signature is not yet read
	gifAtBlock                           // pos is at a block introducer
	gifInExtension                       // pos is at an extension's sub-block size
	gifInImage                           // pos is at the first image's sub-block size
	gifNotFollowable                     // the bytes are not a GIF the scanner follows
)

// gifScanner finds where a GIF's first image ends as the file's bytes arrive,
// resuming where the previous scan stopped. Its zero value is ready to use.
type gifScanner struct {
	state gifScanState
	pos   int // offset of the next byte to examine
}

// scan examines data, the file's bytes so far, each call holding the bytes of
// the call before. It returns the offset just past the first image's data,
// or 0 when data does not reach it yet. ok is false once data is known not to
// be a GIF whose blocks the scanner can follow.
func (s *gifScanner) scan(data []byte) (end int, ok bool) {
	for s.state != gifNotFollowable {
		switch s.state {
		case gifAtHeader:
			if !isGIFSignature(data) {
				s.state = gifNotFollowable
				continue
			}
			if len(data) < gifHeaderBytes {
				return 0, true
			}
			s.pos, s.state = gifHeaderBytes+gifTableBytes(data[10]), gifAtBlock
		case gifAtBlock:
			if s.pos >= len(data) {
				return 0, true
			}
			switch data[s.pos] {
			case 0x21: // extension introducer, then its label and sub-blocks
				s.pos, s.state = s.pos+2, gifInExtension
			case 0x2c: // image descriptor: 9 bytes, then a colour table and the LZW code size
				if s.pos+10 > len(data) {
					return 0, true
				}
				s.pos, s.state = s.pos+10+gifTableBytes(data[s.pos+9])+1, gifInImage
			default: // the trailer before any image, or an unknown block
				s.state = gifNotFollowable
			}
		case gifInExtension, gifInImage:
			for ; s.pos < len(data) && data[s.pos] != 0; s.pos += int(data[s.pos]) + 1 {
			}
			if s.pos >= len(data) {
				return 0, true
			}
			s.pos++ // the block terminator
			if s.state == gifInImage {
				return s.pos, true
			}
			s.state = gifAtBlock
		}
	}
	return 0, false
}

// isGIFSignature reports whether data starts with, or is the start of, a
// GIF87a or GIF89a signature.
func isGIFSignature(data []byte) bool {
	for _, sig := range []string{"GIF87a", "GIF89a"} {
		n := min(len(data), len(sig))
		if string(data[:n]) == sig[:n] {
			return true
		}
	}
	return false
}

// gifTableBytes returns the size of the colour table a GIF packed field
// declares.
func gifTableBytes(packed byte) int {
	if packed&0x80 == 0 {
		return 0
	}
	return 3 << (packed&7 + 1)
}
