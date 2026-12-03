package nbt

// DefaultUntrustedBudget is the accounted size of all NBT that one packet from an untrusted peer may carry.
// It matches the NetworkLittleEndian byte limit, and is far above the NBT a vanilla client sends: a held
// item, or a block entity edit, whose largest form is a few hundred kilobytes and a few thousand tags.
const DefaultUntrustedBudget = maximumNetworkOffset

// untrustedTagCost is charged for every tag and list element decoded from untrusted data, on top of the
// bytes it occupies. A tag can be a single byte on the wire (an empty compound in a list) yet cost tens of
// bytes of memory once decoded, so without this charge a small payload could still allocate many times
// its own size.
const untrustedTagCost = 32

// Budget bounds how much NBT from an untrusted source may be decoded. It is shared by every Decoder it is
// set on, so it can cover all NBT carried by one packet. Every byte read counts against it, as does a fixed
// charge per tag or list element and the memory numeric arrays take once decoded, so the memory a payload
// can make the decoders allocate stays proportional to the budget however the payload is shaped.
// A Budget must not be used by decoders running concurrently.
type Budget struct {
	left int64
}

// NewBudget returns a Budget that allows n accounted bytes.
func NewBudget(n int64) *Budget {
	return &Budget{left: n}
}

// BudgetExhaustedError is returned when decoding untrusted NBT would exceed its Budget.
type BudgetExhaustedError struct{}

// Error ...
func (BudgetExhaustedError) Error() string {
	return "nbt: budget for untrusted data exhausted"
}
