// The key page's size card: for a string, the value's own bytes against
// what the key takes in memory, with the compression saving when the server
// stores it compressed; for other types, the memory and the mean per
// element.

package web

import (
	"fmt"
	"math"
)

// sizeView is the size card.
type sizeView struct {
	Rows []sizeRow
	// Headline sums the comparison up ("Compressed with lz4: 74% smaller");
	// Good colours it as a saving.
	Headline string
	Good     bool
	Note     string
}

// sizeRow is one bar of the card, as wide as its share of the larger row.
type sizeRow struct {
	Label, Value, Class string
	Pct                 float64
}

// buildSize builds the size card from the header; nil when the server gave
// no memory figure.
func buildSize(h keyHeader) *sizeView {
	if h.MemBytes < 0 {
		return nil
	}
	if h.Type != "string" {
		v := &sizeView{Rows: []sizeRow{{Label: "In memory", Value: humanBytes(h.MemBytes), Class: "is-stored", Pct: 100}},
			Note: "Includes the key name and the structure's bookkeeping."}
		if h.Count > 0 {
			v.Headline = fmt.Sprintf("About %s per element", humanBytes(h.MemBytes/h.Count))
		}
		return v
	}
	orig, mem := h.Count, h.MemBytes
	top := float64(max(orig, mem, 1))
	v := &sizeView{Rows: []sizeRow{
		{Label: "Value", Value: humanBytes(orig), Pct: pctOf(orig, top)},
		{Label: "In memory", Value: humanBytes(mem), Class: "is-stored", Pct: pctOf(mem, top)},
	}}
	switch c := h.Compression; {
	case c != "" && c != "none":
		v.Rows[1].Label = "In memory (" + c + ")"
		if orig > 0 && mem < orig {
			v.Headline = fmt.Sprintf("Stored compressed with %s: %s smaller (%.1f× ratio)", c, fmtPct(100*(1-float64(mem)/float64(orig))), float64(orig)/float64(mem))
			v.Good = true
		} else {
			v.Headline = "Stored compressed with " + c
		}
		v.Note = "The viewer below shows the decompressed value, as GET returns it. In memory includes the key name and bookkeeping."
	default:
		v.Note = "Stored as is. In memory includes the key name and bookkeeping, so a small value takes more than its own bytes."
		if h.Compression == "none" && orig >= compressHint {
			v.Note += " Large values like this one can be stored compressed: see the value-compression setting or CLIENT COMPRESSION ON."
		}
	}
	return v
}

// compressHint is the value size from which the size card suggests turning
// compression on.
const compressHint = 4 << 10

// pctOf is n as a percentage of top, at least 1 so a tiny row stays visible.
func pctOf(n int64, top float64) float64 {
	return round2(math.Max(1, 100*float64(n)/top))
}
