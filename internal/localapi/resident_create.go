package localapi

// CommandResidentCreate creates the profile's Resident, On at epoch 1. It
// takes no conversation_id; the settled receipt's ConversationID is the
// Resident. Creating starts no run, job or kernel.
const CommandResidentCreate = "resident.create"

// ResidentCreatePayload is resident.create. Provider and Model are required:
// the Resident never runs on the home default. ConfirmOn must be true, the
// client's proof that it showed the owner what turns On. A profile that
// already has a Resident answers 409 conflict with Details reason
// ReasonResidentExists and resident_id.
type ResidentCreatePayload struct {
	Name      string           `json:"name"`
	Provider  string           `json:"provider"`
	Model     string           `json:"model"`
	Thinking  string           `json:"thinking,omitempty"`
	ConfirmOn bool             `json:"confirm_on"`
	Settings  ResidentSettings `json:"settings"`
}

// ReasonResidentExists is Error.Details["reason"] when a profile already has a Resident.
const ReasonResidentExists = "resident_exists"
