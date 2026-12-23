package statushooks

import (
	"bytes"
	"io"
)

// Inspect reports which publisher the installed marketplace bundle selects.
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
		return "drift"
	}
	if r.covered(client) {
		return "core"
	}
	return "watch"
}
