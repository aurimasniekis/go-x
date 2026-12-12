package ulid

import (
	"strings"
	"testing"
)

// TestDecodeTable checks the constant decode table against the alphabets,
// since it is written out by hand.
func TestDecodeTable(t *testing.T) {
	t.Parallel()
	if len(decodeTable) != 256 {
		t.Fatalf("len(decodeTable) = %d, want 256", len(decodeTable))
	}
	for c := range 256 {
		want := byte(invalid)
		if i := strings.IndexByte(upperAlphabet, byte(c)); i >= 0 {
			want = byte(i)
		}
		if i := strings.IndexByte(lowerAlphabet, byte(c)); i >= 0 {
			want = byte(i)
		}
		if got := decodeTable[c]; got != want {
			t.Errorf("decodeTable[%q] = %#x, want %#x", rune(c), got, want)
		}
	}
	// An exact comparison, not EqualFold: lowerAlphabet must be all lowercase.
	if lowered := strings.ToLower(upperAlphabet); lowered != lowerAlphabet {
		t.Error("lowerAlphabet is not the lowercase of upperAlphabet")
	}
}

// TestEncodeDecodeEveryBit flips each of the 128 bits in turn and checks
// that it survives a round trip, which exercises every shift in both
// directions.
func TestEncodeDecodeEveryBit(t *testing.T) {
	t.Parallel()
	for bit := range Len * 8 {
		var u ULID
		u[bit/8] = 0x80 >> (bit % 8)
		var buf [EncodedLen]byte
		encode(buf[:], &u, upperAlphabet)
		var got ULID
		if err := decode(&got, string(buf[:])); err != nil {
			t.Fatalf("bit %d: decode(%s): %v", bit, buf, err)
		}
		if got != u {
			t.Errorf("bit %d: round trip %x -> %s -> %x", bit, u, buf, got)
		}
	}
}
