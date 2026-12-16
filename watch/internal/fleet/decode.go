package fleet

import (
	"bytes"
	"encoding/json"
	"errors"
	"strings"
	"unicode/utf8"
)

// Decode accepts one bounded-by-caller object. encoding/json normally merges
// repeated fields (even case variants), which could turn a hold into an exit.
func Decode(data []byte, dst any) error {
	data = bytes.TrimSpace(data)
	if len(data) == 0 || data[0] != '{' || !utf8.Valid(data) || !json.Valid(data) ||
		!uniqueKeys(json.NewDecoder(bytes.NewReader(data)), 0) {
		return errors.New("invalid or ambiguous fleet JSON")
	}
	d := json.NewDecoder(bytes.NewReader(data))
	d.DisallowUnknownFields()
	if d.Decode(dst) != nil {
		return errors.New("invalid fleet fields")
	}
	return nil
}

func uniqueKeys(d *json.Decoder, depth int) bool {
	if depth > 12 {
		return false
	}
	tok, err := d.Token()
	if err != nil {
		return false
	}
	if _, ok := tok.(json.Delim); !ok {
		return true
	}
	seen := make(map[string]bool)
	for d.More() {
		if tok == json.Delim('{') {
			key, err := d.Token()
			s, ok := key.(string)
			// encoding/json folds U+017F into 's' for struct fields. Fleet
			// keys and repository names are ASCII, so exclude such aliases.
			if err != nil || !ok || len(s) != utf8.RuneCountInString(s) {
				return false
			}
			s = strings.ToLower(s)
			if seen[s] {
				return false
			}
			seen[s] = true
		}
		if !uniqueKeys(d, depth+1) {
			return false
		}
	}
	_, err = d.Token()
	return err == nil
}
