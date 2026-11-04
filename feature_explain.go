package ublk

import (
	"errors"

	"ublk.ehrlich.dev/go-ublk/internal/ctrl"
)

// FeatureExplanation describes negotiation against a supplied feature report.
// Effective is zero when negotiation refuses the request. Unknown contains
// requested bits whose support cannot be determined from an unknown report.
type FeatureExplanation struct {
	Requested uint64 `json:"requested"`
	Effective uint64 `json:"effective"`
	Missing   uint64 `json:"missing"`
	Unknown   uint64 `json:"unknown"`
	Conflict  string `json:"conflict"`
}

// ExplainFeatures applies the same flag negotiation used for device creation,
// without inspecting the host. supported is only authoritative when known is true.
func ExplainFeatures(requested, supported uint64, known bool) FeatureExplanation {
	result := FeatureExplanation{Requested: requested}
	if known {
		result.Missing = requested &^ supported
	} else {
		result.Unknown = requested
	}
	effective, err := ctrl.Negotiate(requested, ctrl.FeatureSet{Flags: supported, Known: known})
	result.Effective = effective
	var conflict *ctrl.FeatureConflictError
	if errors.As(err, &conflict) {
		result.Conflict = conflict.Rule
	}
	return result
}
