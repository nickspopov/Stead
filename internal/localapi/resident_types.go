package localapi

// Resident is GET /v1/profiles/{profile}/resident: the profile's Resident
// conversation and its lifecycle. Mode is on, stopping or off; Epoch counts
// Off to On transitions. A profile without a Resident answers 404 not_found
// with Details reason ReasonNoResident. The route never creates one.
type Resident struct {
	ID    string `json:"id"`
	Mode  string `json:"mode"`
	Epoch int64  `json:"epoch"`
}

// ReasonNoResident is Error.Details["reason"] when a profile has no Resident.
const ReasonNoResident = "no_resident"
