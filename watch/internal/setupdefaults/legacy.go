package setupdefaults

import "encoding/json"

// Tri is a three-state boolean: omitted, true or an explicit false. A legacy
// `sandboxEnabled: false` is an explicit denial and must not read as omitted.
type Tri string

const (
	TriAbsent Tri = ""
	TriTrue   Tri = "true"
	TriFalse  Tri = "false"
)

func triOf(v bool) Tri {
	if v {
		return TriTrue
	}
	return TriFalse
}

// MapLegacy maps the legacy `sandboxEnabled` alias, together with the canonical
// `sandbox.enabled`, found in one decoded config object. The canonical key wins
// when both are present. A malformed key, or a case variant of one, is reported
// as a blocking diagnostic and reads as absent: it never turns the sandbox on or
// off, and a malformed canonical key is not overridden by the alias.
func MapLegacy(file map[string]json.RawMessage) (Tri, []Diagnostic) {
	diags := variantDiags(file, ScopeRepo, "", "sandbox", "sandboxEnabled")
	canonicalBad := len(variantDiags(file, ScopeRepo, "", "sandbox")) > 0

	alias := TriAbsent
	if raw, has := file["sandboxEnabled"]; has {
		if v, ok := asBool(raw); ok {
			alias = triOf(v)
		} else {
			diags = append(diags, newDiagnostic(DiagMalformed, "sandboxEnabled", ScopeRepo))
		}
	}

	canonical := TriAbsent
	if raw, has := file["sandbox"]; has {
		if block, ok := asObject(raw); !ok {
			canonicalBad = true
			diags = append(diags, newDiagnostic(DiagMalformed, "sandbox", ScopeRepo))
		} else {
			if vs := variantDiags(block, ScopeRepo, "sandbox.", "enabled"); len(vs) > 0 {
				canonicalBad = true
				diags = append(diags, vs...)
			}
			if member, has := block["enabled"]; has {
				if v, ok := asBool(member); ok {
					canonical = triOf(v)
				} else {
					canonicalBad = true
					diags = append(diags, newDiagnostic(DiagMalformed, "sandbox.enabled", ScopeRepo))
				}
			}
		}
	}

	switch {
	case canonicalBad:
		return TriAbsent, diags
	case canonical == TriAbsent:
		return alias, diags
	case alias == TriAbsent:
		return canonical, diags
	case alias == canonical:
		return canonical, append(diags, newDiagnostic(DiagLegacyRedundant, "sandboxEnabled", ScopeRepo))
	default:
		return canonical, append(diags, newDiagnostic(DiagLegacyConflict, "sandboxEnabled", ScopeRepo))
	}
}

// ReverseLegacy maps a resolved value back to the legacy alias for rollback.
// The bool is false when the alias should be omitted.
func ReverseLegacy(t Tri) (json.RawMessage, bool) {
	switch t {
	case TriTrue:
		return json.RawMessage("true"), true
	case TriFalse:
		return json.RawMessage("false"), true
	default:
		// Absent, and any value outside the closed set, omits the alias.
		return nil, false
	}
}
