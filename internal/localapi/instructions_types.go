package localapi

// CapabilityOwnerInstructions advertises GET/POST /v1/profiles/{profile}/instructions.
const CapabilityOwnerInstructions = "owner.instructions"

// ReasonDamaged marks an error returned because the stored owner instructions
// record is unreadable and must be replaced explicitly.
const ReasonDamaged = "damaged"

// OwnerInstructionsView is GET and POST /v1/profiles/{profile}/instructions.
type OwnerInstructionsView struct {
	Text string `json:"text"`
}

// OwnerInstructionsRequest is POST /v1/profiles/{profile}/instructions.
// Base is the text the edit started from, or nil (JSON null) to replace a damaged record.
type OwnerInstructionsRequest struct {
	Text string  `json:"text"`
	Base *string `json:"base"`
}
