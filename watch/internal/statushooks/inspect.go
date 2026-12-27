package statushooks

import (
	"bytes"
	"io"
)

// Inspect reports which publisher the installed marketplace bundle selects,
// or "pilot" for an unapproved bundle without status hooks.
// It proves neither client enablement nor delivery. Never echo plugin content
// or a parse error from an untrusted cache to the terminal.
func Inspect(client string, src io.Reader) string {
	return reviewed.inspect(client, src)
}

func (r release) inspect(client string, src io.Reader) string {
	// The generator bounds all reads and preserves the exact input on a no-op.
	// Use the same ownership checks, including bootstrap and required receipts.
	var original, planned bytes.Buffer
	if err := r.generate(client, io.TeeReader(src, &original), &planned); err != nil {
		return "unknown"
	}
	if !bytes.Equal(original.Bytes(), planned.Bytes()) {
		// The reader is consumed; check the buffered input. A pilot bundle is
		// one that pilot mode would leave unchanged.
		var pilot bytes.Buffer
		if err := transform(client, true, bytes.NewReader(original.Bytes()), &pilot); err == nil &&
			bytes.Equal(original.Bytes(), pilot.Bytes()) {
			return "pilot"
		}
		return "drift"
	}
	if r.covered(client) {
		return "core"
	}
	return "watch"
}
