package localapi

// CapabilityOwnerInstructions advertises GET/POST /v1/profiles/{profile}/instructions.
const CapabilityOwnerInstructions = "owner.instructions"

// ReasonDamaged marks an error returned because the stored owner instructions
// record is unreadable and must be replaced explicitly.
const ReasonDamaged = "damaged"

// OwnerInstructionsView is GET and POST /v1/profiles/{profile}/instructions.
type OwnerInstructionsView struct {
	Text     string `json:"text"`
	Revision int64  `json:"revision"`
	MaxChars int    `json:"max_chars"`
}

// OwnerInstructionsRequest is POST /v1/profiles/{profile}/instructions.
type OwnerInstructionsRequest struct {
	Text           string `json:"text"`
	Revision       int64  `json:"revision"`
	ReplaceDamaged bool   `json:"replace_damaged,omitempty"`
}
