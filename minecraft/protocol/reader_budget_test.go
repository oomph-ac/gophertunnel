package protocol

import (
	"bytes"
	"fmt"
	"runtime"
	"strings"
	"testing"

	"github.com/sandertv/gophertunnel/minecraft/nbt"
)

// floodItem returns an item whose user data holds a list of n empty compounds, one byte each on the wire.
func floodItem(n int) ItemStack {
	list := make([]any, n)
	for i := range list {
		list[i] = map[string]any{}
	}
	return ItemStack{ItemType: ItemType{NetworkID: 1}, Count: 1, NBTData: map[string]any{"x": list}}
}

// recoverErr turns a Reader panic into an error.
func recoverErr(err *error) {
	if r := recover(); r != nil {
		*err = fmt.Errorf("%v", r)
	}
}

func readItem(data []byte, limits bool) (x ItemStack, err error) {
	defer recoverErr(&err)
	NewReader(bytes.NewBuffer(data), 0, limits).Item(&x)
	return x, nil
}

// TestReaderBoundsItemNBTFlood reads an item whose user data is a list of empty compounds. A Reader with
// limits, as used for packets from clients, rejects it and allocates little; one without limits, as used
// for trusted data, still decodes it.
func TestReaderBoundsItemNBTFlood(t *testing.T) {
	const n = 100_000
	var buf bytes.Buffer
	item := floodItem(n)
	NewWriter(&buf, 0).Item(&item)
	data := buf.Bytes()

	var before, after runtime.MemStats
	runtime.ReadMemStats(&before)
	_, err := readItem(data, true)
	runtime.ReadMemStats(&after)
	if err == nil {
		t.Fatal("a Reader with limits decoded an item NBT flood")
	}
	if delta := after.TotalAlloc - before.TotalAlloc; delta > 16<<20 {
		t.Fatalf("reading a %d-byte item allocated %d bytes, want at most 16 MiB", len(data), delta)
	}

	x, err := readItem(data, false)
	if err != nil {
		t.Fatalf("a Reader without limits failed: %v", err)
	}
	if got := len(x.NBTData["x"].([]any)); got != n {
		t.Fatalf("decoded %d compounds, want %d", got, n)
	}
}

// TestReaderSharesNBTBudget reads a block entity's NBT and an item with one Reader, as a single packet
// would. Each fits on its own, but together they exceed the budget, so a Reader with limits rejects the
// item; the budget follows the item's user data into its own Reader.
func TestReaderSharesNBTBudget(t *testing.T) {
	var buf bytes.Buffer
	w := NewWriter(&buf, 0)
	blockEntity := map[string]any{"x": make([]byte, 3<<20)}
	w.NBT(&blockEntity, nbt.NetworkLittleEndian)
	item := ItemStack{ItemType: ItemType{NetworkID: 1}, Count: 1, NBTData: map[string]any{"x": make([]byte, 2<<20)}}
	w.Item(&item)
	data := buf.Bytes()

	read := func(limits bool) (blockEntityErr, itemErr error) {
		r := NewReader(bytes.NewBuffer(data), 0, limits)
		func() {
			defer recoverErr(&blockEntityErr)
			var m map[string]any
			r.NBT(&m, nbt.NetworkLittleEndian)
		}()
		func() {
			defer recoverErr(&itemErr)
			var x ItemStack
			r.Item(&x)
		}()
		return
	}
	blockEntityErr, itemErr := read(true)
	if blockEntityErr != nil {
		t.Fatalf("the block entity alone was rejected: %v", blockEntityErr)
	}
	if itemErr == nil || !strings.Contains(itemErr.Error(), nbt.BudgetExhaustedError{}.Error()) {
		t.Fatalf("item err = %v, want the shared budget exhausted", itemErr)
	}
	if blockEntityErr, itemErr = read(false); blockEntityErr != nil || itemErr != nil {
		t.Fatalf("a Reader without limits failed: block entity %v, item %v", blockEntityErr, itemErr)
	}
}
