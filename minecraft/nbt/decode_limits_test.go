package nbt

import (
	"bytes"
	"runtime"
	"testing"
)

// writeVaruint32 writes x as an unsigned LEB128 varint.
func writeVaruint32(buf *bytes.Buffer, x uint32) {
	for x >= 0x80 {
		buf.WriteByte(byte(x) | 0x80)
		x >>= 7
	}
	buf.WriteByte(byte(x))
}

// writeNBTString writes a NetworkLittleEndian NBT string (varuint32 length + bytes).
func writeNBTString(buf *bytes.Buffer, s string) {
	writeVaruint32(buf, uint32(len(s)))
	buf.WriteString(s)
}

// writeZigzag32 writes v as a NetworkLittleEndian NBT int32 (zigzag varint).
func writeZigzag32(buf *bytes.Buffer, v int32) {
	writeVaruint32(buf, uint32((v<<1)^(v>>31)))
}

// rootList builds a NetworkLittleEndian NBT compound holding a single TAG_List field "x" whose
// element type is elementTag and whose declared length is declared, with no element bytes following.
func rootList(elementTag byte, declared int32) []byte {
	var buf bytes.Buffer
	buf.WriteByte(0x0A) // root TAG_Compound
	writeNBTString(&buf, "")
	buf.WriteByte(0x09) // field TAG_List
	writeNBTString(&buf, "x")
	buf.WriteByte(elementTag)
	writeZigzag32(&buf, declared)
	return buf.Bytes()
}

func totalAlloc() uint64 {
	var ms runtime.MemStats
	runtime.ReadMemStats(&ms)
	return ms.TotalAlloc
}

// TestDecodeListLengthBounded ensures a NetworkLittleEndian list whose declared length far exceeds
// the bytes actually present is rejected before the backing slice is allocated. Before the fix a
// ~12-byte packet forced a multi-megabyte allocation (and, at length ~int32 max, an OOM crash)
// because the generic list, Int32Slice and Int64Slice branches allocated for the declared length
// up front. The byte and byte-array branches were already guarded by checkRemaining.
func TestDecodeListLengthBounded(t *testing.T) {
	const (
		tagByte     = 0x01
		tagInt32    = 0x03
		tagInt64    = 0x04
		tagString   = 0x08
		tagList     = 0x09
		tagCompound = 0x0A
	)
	for _, tc := range []struct {
		name       string
		elementTag byte
	}{
		{"compound", tagCompound},
		{"list", tagList},
		{"string", tagString},
		{"int32", tagInt32},
		{"int64", tagInt64},
		{"byte", tagByte},
	} {
		t.Run(tc.name, func(t *testing.T) {
			data := rootList(tc.elementTag, 1<<28) // 268M elements, zero element bytes

			var m map[string]any
			before := totalAlloc()
			err := UnmarshalEncoding(data, &m, NetworkLittleEndian)
			delta := totalAlloc() - before

			if err == nil {
				t.Fatalf("expected a decode error for an oversized %s list, got nil", tc.name)
			}
			if delta > 1<<20 {
				t.Fatalf("decoding a %d-byte %s-list bomb allocated %d bytes; guard missing", len(data), tc.name, delta)
			}
		})
	}
}

// TestDecodeListValidStillWorks confirms the guard does not reject a well-formed list that fits
// within the payload.
func TestDecodeListValidStillWorks(t *testing.T) {
	var buf bytes.Buffer
	buf.WriteByte(0x0A) // root TAG_Compound
	writeNBTString(&buf, "")
	buf.WriteByte(0x09) // field TAG_List
	writeNBTString(&buf, "nums")
	buf.WriteByte(0x03)     // element type = TAG_Int32
	writeZigzag32(&buf, 3)  // 3 elements
	writeZigzag32(&buf, 10) // and the three values
	writeZigzag32(&buf, 20)
	writeZigzag32(&buf, 30)
	buf.WriteByte(0x00) // root TAG_End

	var m map[string]any
	if err := UnmarshalEncoding(buf.Bytes(), &m, NetworkLittleEndian); err != nil {
		t.Fatalf("valid list failed to decode: %v", err)
	}
	nums, ok := m["nums"].([]int32)
	if !ok || len(nums) != 3 || nums[0] != 10 || nums[2] != 30 {
		t.Fatalf("decoded list mismatch: %#v", m["nums"])
	}
}
