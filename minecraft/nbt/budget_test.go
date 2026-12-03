package nbt

import (
	"bytes"
	"encoding/binary"
	"errors"
	"fmt"
	"math"
	"reflect"
	"strings"
	"testing"
)

// decodeUntrusted decodes NetworkLittleEndian data into an any with a budget of n bytes.
func decodeUntrusted(data []byte, n int64) error {
	dec := NewDecoderWithEncoding(bytes.NewBuffer(data), NetworkLittleEndian)
	dec.Budget = NewBudget(n)
	var v any
	return dec.Decode(&v)
}

// TestUntrustedBudgetReservesNestedLists nests lists 64 deep, each declaring as many elements as the budget
// allows, with padding so each declared length fits the payload. Every level allocates its slice before
// reading any element, so unless the storage is charged when allocated, each level reserves the same unspent
// budget and the nesting allocates 64 times the budget's worth of slices.
func TestUntrustedBudgetReservesNestedLists(t *testing.T) {
	const depth = 64
	length := int32(DefaultUntrustedBudget/untrustedTagCost - 4096)
	var buf bytes.Buffer
	buf.WriteByte(0x0A)
	writeNBTString(&buf, "")
	buf.WriteByte(0x09)
	writeNBTString(&buf, "x")
	for range depth {
		buf.WriteByte(0x09) // a list of lists
		writeZigzag32(&buf, length)
	}
	buf.WriteByte(0x01) // the innermost list holds bytes, and is empty
	writeZigzag32(&buf, 0)
	buf.Write(make([]byte, length))

	before := totalAlloc()
	err := decodeUntrusted(buf.Bytes(), DefaultUntrustedBudget)
	delta := totalAlloc() - before
	if !errors.As(err, new(BudgetExhaustedError)) {
		t.Fatalf("err = %v, want BudgetExhaustedError", err)
	}
	if delta > 16<<20 {
		t.Fatalf("decoding nested lists allocated %d bytes, want at most 16 MiB", delta)
	}
}

// TestUntrustedBudgetChecksFinalRead decodes a root TAG_Double whose tag and name fit the budget but whose
// eight value bytes pass it. Reads are only checked at tag and element boundaries, and a root scalar has
// neither after its value, so Decode must check the limit itself before reporting success.
func TestUntrustedBudgetChecksFinalRead(t *testing.T) {
	var buf bytes.Buffer
	buf.WriteByte(0x06) // TAG_Double
	writeNBTString(&buf, "")
	buf.Write(make([]byte, 8))
	if err := decodeUntrusted(buf.Bytes(), untrustedTagCost+2+4); !errors.As(err, new(BudgetExhaustedError)) {
		t.Fatalf("err = %v, want BudgetExhaustedError", err)
	}
}

// TestUntrustedBudgetChargesFixedWidthListOnce decodes a little-endian int32 list worth 70% of the budget.
// Its buffer is reinterpreted in place, so it must be charged once, not as if it were copied.
func TestUntrustedBudgetChargesFixedWidthListOnce(t *testing.T) {
	n := DefaultUntrustedBudget * 7 / 10 / 4
	data, err := MarshalEncoding(map[string]any{"x": make([]int32, n)}, LittleEndian)
	if err != nil {
		t.Fatal(err)
	}
	dec := NewDecoderWithEncoding(bytes.NewBuffer(data), LittleEndian)
	dec.Budget = NewBudget(DefaultUntrustedBudget)
	var m map[string]any
	if err := dec.Decode(&m); err != nil {
		t.Fatalf("a %d-byte int32 list was rejected: %v", len(data), err)
	}
}

// paddedValue is a typed map value much larger than the NBT that fills it.
type paddedValue struct {
	Pad [4096]byte
}

// TestUntrustedBudgetChargesTypedMapValues decodes 1000 empty compounds into a map of 4 KiB values. The
// wire bytes and tag charges are small, so each value's storage must be charged before it is allocated.
func TestUntrustedBudgetChargesTypedMapValues(t *testing.T) {
	var buf bytes.Buffer
	buf.WriteByte(0x0A)
	writeNBTString(&buf, "")
	for i := range 1000 {
		buf.WriteByte(0x0A)
		writeNBTString(&buf, fmt.Sprint(i))
		buf.WriteByte(0x00)
	}
	buf.WriteByte(0x00)

	dec := NewDecoderWithEncoding(bytes.NewBuffer(buf.Bytes()), NetworkLittleEndian)
	dec.Budget = NewBudget(1 << 20)
	var m map[string]paddedValue
	if err := dec.Decode(&m); !errors.As(err, new(BudgetExhaustedError)) {
		t.Fatalf("err = %v, want BudgetExhaustedError", err)
	}
}

// TestUntrustedBudgetErrorFromIntList checks that an int32 list too large for the budget reports the budget,
// not truncated data, so callers can tell the two apart.
func TestUntrustedBudgetErrorFromIntList(t *testing.T) {
	var buf bytes.Buffer
	buf.WriteByte(0x0A)
	writeNBTString(&buf, "")
	buf.WriteByte(0x09)
	writeNBTString(&buf, "x")
	buf.WriteByte(0x03)
	writeZigzag32(&buf, 1000)
	buf.Write(make([]byte, 1000))
	buf.WriteByte(0x00)
	if err := decodeUntrusted(buf.Bytes(), 1000); !errors.As(err, new(BudgetExhaustedError)) {
		t.Fatalf("err = %v, want BudgetExhaustedError", err)
	}
}

// TestUntrustedBudgetChargesIntArrayCopy decodes an int32 array that fits the budget only if the array the
// decoded values are copied into is left uncharged.
func TestUntrustedBudgetChargesIntArrayCopy(t *testing.T) {
	var buf bytes.Buffer
	buf.WriteByte(0x0A)
	writeNBTString(&buf, "")
	buf.WriteByte(0x0B) // TAG_Int_Array
	writeNBTString(&buf, "x")
	writeZigzag32(&buf, 100)
	buf.Write(make([]byte, 100))
	buf.WriteByte(0x00)
	if err := decodeUntrusted(buf.Bytes(), 700); !errors.As(err, new(BudgetExhaustedError)) {
		t.Fatalf("err = %v, want BudgetExhaustedError", err)
	}
}

// TestUntrustedBudgetFreshOnReusedDecoder sets a budget of math.MaxInt64 on a decoder that already decoded a
// value. The budget must apply from the current offset without overflowing.
func TestUntrustedBudgetFreshOnReusedDecoder(t *testing.T) {
	one, err := MarshalEncoding(map[string]any{"a": int32(1)}, NetworkLittleEndian)
	if err != nil {
		t.Fatal(err)
	}
	dec := NewDecoderWithEncoding(bytes.NewBuffer(append(append([]byte{}, one...), one...)), NetworkLittleEndian)
	var m map[string]any
	if err := dec.Decode(&m); err != nil {
		t.Fatal(err)
	}
	dec.Budget = NewBudget(math.MaxInt64)
	if err := dec.Decode(&m); err != nil {
		t.Fatalf("second decode with a fresh budget: %v", err)
	}
}

// TestUntrustedBudgetChecksStringBeforeAllocating decodes a string that is present in the payload but larger
// than the whole budget. It must be rejected before a buffer for it is allocated.
func TestUntrustedBudgetChecksStringBeforeAllocating(t *testing.T) {
	var buf bytes.Buffer
	buf.WriteByte(0x0A)
	writeNBTString(&buf, "")
	buf.WriteByte(0x08) // TAG_String
	writeNBTString(&buf, "x")
	writeNBTString(&buf, strings.Repeat("a", 30000))
	buf.WriteByte(0x00)

	before := totalAlloc()
	err := decodeUntrusted(buf.Bytes(), 1024)
	delta := totalAlloc() - before
	if !errors.As(err, new(BudgetExhaustedError)) {
		t.Fatalf("err = %v, want BudgetExhaustedError", err)
	}
	if delta > 16<<10 {
		t.Fatalf("rejecting the string allocated %d bytes", delta)
	}
}

// TestUntrustedBudgetStopsIntListRead decodes an int32 list whose values fit in memory but whose five-byte
// encodings pass the budget before the (truncated) input ends. Reading must stop at the budget, reporting it
// rather than running on to a buffer overrun.
func TestUntrustedBudgetStopsIntListRead(t *testing.T) {
	var buf bytes.Buffer
	buf.WriteByte(0x09)
	writeNBTString(&buf, "")
	buf.WriteByte(0x03)
	writeZigzag32(&buf, 30)
	for range 20 { // ten values short of the declared 30
		writeZigzag32(&buf, math.MinInt32)
	}
	if err := decodeUntrusted(buf.Bytes(), 200); !errors.As(err, new(BudgetExhaustedError)) {
		t.Fatalf("err = %v, want BudgetExhaustedError", err)
	}
}

// nestedLists encodes a root compound whose field "x" is a list nested directly in lists depth times, each
// holding the next as its only element, two bytes a level.
func nestedLists(depth int) []byte {
	var buf bytes.Buffer
	buf.WriteByte(0x0A)
	writeNBTString(&buf, "")
	buf.WriteByte(0x09)
	writeNBTString(&buf, "x")
	for range depth {
		buf.WriteByte(0x09)
		writeZigzag32(&buf, 1)
	}
	buf.WriteByte(0x01) // the innermost list holds bytes and is empty
	writeZigzag32(&buf, 0)
	buf.WriteByte(0x00)
	return buf.Bytes()
}

// TestListNestingDepthLimited nests lists 1000 deep. A list nested in a list never reads a tag, where the
// nesting limit used to be checked, so this recursed without limit: millions of levels fit in a packet and
// overflow the goroutine stack, which crashes the process. It must stop at the limit, trusted or not.
func TestListNestingDepthLimited(t *testing.T) {
	data := nestedLists(1000)
	var m map[string]any
	if err := UnmarshalEncoding(data, &m, NetworkLittleEndian); !errors.As(err, new(MaximumDepthReachedError)) {
		t.Fatalf("trusted: err = %v, want MaximumDepthReachedError", err)
	}
	if err := decodeUntrusted(data, DefaultUntrustedBudget); !errors.As(err, new(MaximumDepthReachedError)) {
		t.Fatalf("untrusted: err = %v, want MaximumDepthReachedError", err)
	}
}

// nestedSlice returns a value of depth lists, each holding the next as its only element.
func nestedSlice(depth int) any {
	v := []any{}
	for range depth - 1 {
		v = []any{v}
	}
	return v
}

// TestListNestingBoundary checks that the encoder and decoder agree on the nesting limit: lists nested
// exactly maximumNestingDepth deep round-trip, and one level more is refused by the encoder.
func TestListNestingBoundary(t *testing.T) {
	data, err := MarshalEncoding(nestedSlice(maximumNestingDepth), NetworkLittleEndian)
	if err != nil {
		t.Fatalf("encoding %d nested lists: %v", maximumNestingDepth, err)
	}
	var v any
	if err := UnmarshalEncoding(data, &v, NetworkLittleEndian); err != nil {
		t.Fatalf("decoding %d nested lists: %v", maximumNestingDepth, err)
	}
	if _, err := MarshalEncoding(nestedSlice(maximumNestingDepth+1), NetworkLittleEndian); !errors.As(err, new(MaximumDepthReachedError)) {
		t.Fatalf("encoding %d nested lists: err = %v, want MaximumDepthReachedError", maximumNestingDepth+1, err)
	}
}

// TestUntrustedBudgetChargesStructFieldLookup decodes an empty compound into a struct with 1000 fields.
// Building the field lookup allocates per field however little the compound holds, so it must be charged.
func TestUntrustedBudgetChargesStructFieldLookup(t *testing.T) {
	fields := make([]reflect.StructField, 1000)
	for i := range fields {
		fields[i] = reflect.StructField{Name: fmt.Sprintf("F%d", i), Type: reflect.TypeFor[int32]()}
	}
	v := reflect.New(reflect.StructOf(fields))

	dec := NewDecoderWithEncoding(bytes.NewBuffer([]byte{0x0A, 0x00, 0x00}), NetworkLittleEndian)
	dec.Budget = NewBudget(8 << 10)
	if err := dec.Decode(v.Interface()); !errors.As(err, new(BudgetExhaustedError)) {
		t.Fatalf("err = %v, want BudgetExhaustedError", err)
	}
}

// TestUntrustedBudgetReportedOnTruncatedVarint decodes an int32 list whose last value is cut off mid-varint
// after passing the budget. The decoder must report the budget, not the truncation, since the budget ran out
// first.
func TestUntrustedBudgetReportedOnTruncatedVarint(t *testing.T) {
	data := []byte{0x09, 0x00, 0x03, 0x0A, 0x00, 0x00, 0x00, 0x80, 0x80} // root int32 list of 5, the 4th cut off
	if err := decodeUntrusted(data, 60); !errors.As(err, new(BudgetExhaustedError)) {
		t.Fatalf("err = %v, want BudgetExhaustedError", err)
	}
}

// TestNumericListsDoNotLeakDepth decodes a compound with 1000 int32 lists. Numeric lists must give back the
// depth they take, or the compound is rejected as too deeply nested after 512 of them.
func TestNumericListsDoNotLeakDepth(t *testing.T) {
	fields := make(map[string]any, 1000)
	for i := range 1000 {
		fields[fmt.Sprint(i)] = []int32{1}
	}
	data, err := MarshalEncoding(fields, NetworkLittleEndian)
	if err != nil {
		t.Fatal(err)
	}
	var m map[string]any
	if err := UnmarshalEncoding(data, &m, NetworkLittleEndian); err != nil {
		t.Fatalf("a compound of 1000 int32 lists was rejected: %v", err)
	}
	if len(m) != 1000 {
		t.Fatalf("decoded %d fields, want 1000", len(m))
	}
}

// TestUntrustedBudgetChargesTypedMapCopies decodes 1000 empty compounds into a map of 4 KiB values with a
// budget that covers one copy of each value but not two. The value is allocated and then copied into the
// map's own storage, so both copies count.
func TestUntrustedBudgetChargesTypedMapCopies(t *testing.T) {
	var buf bytes.Buffer
	buf.WriteByte(0x0A)
	writeNBTString(&buf, "")
	for i := range 1000 {
		buf.WriteByte(0x0A)
		writeNBTString(&buf, fmt.Sprint(i))
		buf.WriteByte(0x00)
	}
	buf.WriteByte(0x00)

	dec := NewDecoderWithEncoding(bytes.NewBuffer(buf.Bytes()), NetworkLittleEndian)
	dec.Budget = NewBudget(6 << 20)
	var m map[string]paddedValue
	if err := dec.Decode(&m); !errors.As(err, new(BudgetExhaustedError)) {
		t.Fatalf("err = %v, want BudgetExhaustedError", err)
	}
}

// TestUntrustedBudgetChargesArrayBoxing decodes a 1 MiB TAG_Byte_Array into an interface with a budget that
// covers the bytes read and the array they are copied into, but not the further copy that storing the array
// in the interface makes.
func TestUntrustedBudgetChargesArrayBoxing(t *testing.T) {
	var arr [1 << 20]byte
	data, err := MarshalEncoding(map[string]any{"x": arr}, NetworkLittleEndian)
	if err != nil {
		t.Fatal(err)
	}
	if err := decodeUntrusted(data, 5<<19); !errors.As(err, new(BudgetExhaustedError)) {
		t.Fatalf("err = %v, want BudgetExhaustedError", err)
	}
}

// TestTrustedNumericListErrorsUnchanged decodes an int32 list with a negative length without a budget. It must
// keep reporting the BufferOverrunError it always has.
func TestTrustedNumericListErrorsUnchanged(t *testing.T) {
	var buf bytes.Buffer
	buf.WriteByte(0x0A)
	writeNBTString(&buf, "")
	buf.WriteByte(0x09)
	writeNBTString(&buf, "x")
	buf.WriteByte(0x03)
	writeZigzag32(&buf, -1)
	buf.WriteByte(0x00)
	var m map[string]any
	if err := UnmarshalEncoding(buf.Bytes(), &m, NetworkLittleEndian); !errors.As(err, new(BufferOverrunError)) {
		t.Fatalf("err = %v, want BufferOverrunError", err)
	}
}

// TestTruncatedStringNotAllocated decodes a string that declares 32767 bytes but carries none. The decoder
// must reject it before allocating a buffer for the declared length.
func TestTruncatedStringNotAllocated(t *testing.T) {
	for _, enc := range []Encoding{NetworkLittleEndian, LittleEndian} {
		var buf bytes.Buffer
		buf.WriteByte(0x0A)
		writeName(&buf, enc, "")
		buf.WriteByte(0x08) // TAG_String
		writeName(&buf, enc, "x")
		if enc == NetworkLittleEndian {
			writeVaruint32(&buf, math.MaxInt16)
		} else {
			_ = binary.Write(&buf, binary.LittleEndian, int16(math.MaxInt16))
		}

		var m map[string]any
		before := totalAlloc()
		err := UnmarshalEncoding(buf.Bytes(), &m, enc)
		delta := totalAlloc() - before
		if err == nil {
			t.Fatalf("%T: decoded a truncated string", enc)
		}
		if delta > 16<<10 {
			t.Fatalf("%T: rejecting a truncated string allocated %d bytes", enc, delta)
		}
	}
}

// emptyCompoundList encodes a root compound holding a list "x" of n empty compounds, one TAG_End byte each.
func emptyCompoundList(enc Encoding, n int) []byte {
	var buf bytes.Buffer
	buf.WriteByte(0x0A)
	writeName(&buf, enc, "")
	buf.WriteByte(0x09)
	writeName(&buf, enc, "x")
	buf.WriteByte(0x0A)
	if enc == NetworkLittleEndian {
		writeZigzag32(&buf, int32(n))
	} else {
		_ = binary.Write(&buf, binary.LittleEndian, int32(n))
	}
	buf.Write(make([]byte, n))
	buf.WriteByte(0x00)
	return buf.Bytes()
}

func writeName(buf *bytes.Buffer, enc Encoding, s string) {
	if enc == NetworkLittleEndian {
		writeNBTString(buf, s)
		return
	}
	_ = binary.Write(buf, binary.LittleEndian, int16(len(s)))
	buf.WriteString(s)
}

// TestUntrustedBudgetBoundsEmptyCompoundFlood decodes the worst shape for memory: a list of empty compounds,
// one byte each on the wire but a map each once decoded. Without a budget 4 MiB of it allocates ~320 MiB.
// With one, decoding stops early and allocates a small amount, whether the list's length is rejected up
// front or the elements run the budget out one by one.
func TestUntrustedBudgetBoundsEmptyCompoundFlood(t *testing.T) {
	for _, enc := range []struct {
		name string
		e    Encoding
	}{{"network", NetworkLittleEndian}, {"little endian", LittleEndian}} {
		for _, n := range []int{4 << 20, DefaultUntrustedBudget/untrustedTagCost - 1024} {
			t.Run(fmt.Sprintf("%s/%d", enc.name, n), func(t *testing.T) {
				data := emptyCompoundList(enc.e, n)
				dec := NewDecoderWithEncoding(bytes.NewBuffer(data), enc.e)
				dec.Budget = NewBudget(DefaultUntrustedBudget)

				var m map[string]any
				before := totalAlloc()
				err := dec.Decode(&m)
				delta := totalAlloc() - before

				if !errors.As(err, new(BudgetExhaustedError)) {
					t.Fatalf("err = %v, want BudgetExhaustedError", err)
				}
				if delta > 16<<20 {
					t.Fatalf("decoding allocated %d bytes, want at most 16 MiB", delta)
				}
			})
		}
	}
}

// TestUntrustedBudgetIsShared decodes two values against one budget, as all the NBT of one packet is: the
// first fits, the second does not.
func TestUntrustedBudgetIsShared(t *testing.T) {
	data, err := MarshalEncoding(map[string]any{"x": make([]byte, 3<<20)}, LittleEndian)
	if err != nil {
		t.Fatal(err)
	}
	budget := NewBudget(DefaultUntrustedBudget)
	for i, wantOK := range []bool{true, false} {
		dec := NewDecoderWithEncoding(bytes.NewBuffer(data), LittleEndian)
		dec.Budget = budget
		var m map[string]any
		if err := dec.Decode(&m); (err == nil) != wantOK {
			t.Fatalf("decode %d: err = %v, want success %v", i, err, wantOK)
		}
	}
}

// TestUntrustedBudgetAllowsVanillaItem decodes the largest NBT a vanilla client plausibly sends with an
// item, a shulker box holding 27 written books of 50 full pages, in both encodings.
func TestUntrustedBudgetAllowsVanillaItem(t *testing.T) {
	page := map[string]any{"text": strings.Repeat("a", 256), "photoname": ""}
	pages := make([]any, 50)
	for i := range pages {
		pages[i] = page
	}
	book := map[string]any{
		"Name": "minecraft:written_book", "Count": byte(1), "Damage": int16(0), "Slot": byte(0),
		"tag": map[string]any{"pages": pages, "author": "Steve", "title": "Notes", "generation": int32(0), "xuid": int64(0)},
	}
	items := make([]any, 27)
	for i := range items {
		items[i] = book
	}
	shulker := map[string]any{"Items": items, "display": map[string]any{"Name": "Library"}}

	for _, enc := range []Encoding{LittleEndian, NetworkLittleEndian} {
		data, err := MarshalEncoding(shulker, enc)
		if err != nil {
			t.Fatal(err)
		}
		dec := NewDecoderWithEncoding(bytes.NewBuffer(data), enc)
		dec.Budget = NewBudget(DefaultUntrustedBudget)
		var m map[string]any
		if err := dec.Decode(&m); err != nil {
			t.Fatalf("%T: a %d-byte vanilla item was rejected: %v", enc, len(data), err)
		}
		if got := len(m["Items"].([]any)); got != 27 {
			t.Fatalf("%T: decoded %d items, want 27", enc, got)
		}
	}
}

// TestTrustedDecodingHasNoBudget checks that a decoder without a budget behaves as before: a value larger
// than the untrusted budget still decodes.
func TestTrustedDecodingHasNoBudget(t *testing.T) {
	data, err := MarshalEncoding(map[string]any{"x": make([]byte, DefaultUntrustedBudget+1)}, LittleEndian)
	if err != nil {
		t.Fatal(err)
	}
	var m map[string]any
	if err := UnmarshalEncoding(data, &m, LittleEndian); err != nil {
		t.Fatal(err)
	}
}
