package localapi

// Resident is GET /v1/profiles/{profile}/resident and the answer of POST
// /resident/mode: the profile's Resident conversation and its lifecycle. Mode
// is on, stopping or off; Epoch counts Off to On transitions. Finishing is true
// while the daemon drains a stop; Error is a fixed text after a failed drain of
// the current Stopping epoch. A profile without a Resident answers 404
// not_found with Details reason ReasonNoResident. The route never creates one.
type Resident struct {
	ID        string `json:"id"`
	Mode      string `json:"mode"`
	Epoch     int64  `json:"epoch"`
	Finishing bool   `json:"finishing,omitempty"`
	Error     string `json:"error,omitempty"`
}

// ReasonNoResident is Error.Details["reason"] when a profile has no Resident.
const ReasonNoResident = "no_resident"

// ResidentModeRequest is POST /v1/profiles/{profile}/resident/mode: the
// owner's On or Off of the Resident ID read at Epoch. Confirm must be true.
// A Resident no longer at (ID, Epoch) in a mode the transition starts from
// answers 409 stale_target with Details "mode" and "epoch" of the current
// state; Off again while Stopping retries the drain. Turning On calls no model.
// After a lost answer the client reads GET /resident instead of repeating.
type ResidentModeRequest struct {
	ID      string `json:"id"`
	Epoch   int64  `json:"epoch"`
	Mode    string `json:"mode"`
	Confirm bool   `json:"confirm"`
}

// EventResidentChanged is resident.changed (ResidentChangedPayload): the
// Resident was created, changed mode, finished or failed a drain, or its
// settings were written. Clients refetch the Resident, the conversation list
// and open settings.
const EventResidentChanged = "resident.changed"

// ResidentChangedPayload is the committed mode and epoch at publication.
type ResidentChangedPayload struct {
	Mode  string `json:"mode"`
	Epoch int64  `json:"epoch"`
}
