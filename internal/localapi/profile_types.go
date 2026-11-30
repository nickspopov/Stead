package localapi

// EventProfileChanged carries the Profile item after a lifecycle or name
// change, a create (a new id) or an archive (State ProfileArchived). It is
// emitted by stead host on the merged /v1/events stream; ConversationID is empty.
const EventProfileChanged = "profile.changed"

// ProfileArchived is the State of a profile.changed payload after archive.
const ProfileArchived = "archived"

// ProfileCreateRequest is POST /v1/profiles. Name is required; ID defaults to
// a slug of Name; From (default DefaultProfile) supplies the model and the
// Slack owner/workspace IDs, never Slack tokens; Model is "provider/model".
// Copy names root Markdown memory files copied from From: null or absent
// means ["human.md"], [] means none. Role is one line for persona.md.
type ProfileCreateRequest struct {
	ID    string   `json:"id,omitempty"`
	Name  string   `json:"name"`
	Role  string   `json:"role,omitempty"`
	Model string   `json:"model,omitempty"`
	From  string   `json:"from,omitempty"`
	Copy  []string `json:"copy"`
}

// ProfileRenameRequest is PATCH /v1/profiles/{profile}: display name only.
type ProfileRenameRequest struct {
	Name string `json:"name"`
}

// ProfileArchive is DELETE /v1/profiles/{profile}: Archive is the directory
// name under <root>/archive/.
type ProfileArchive struct {
	ID      string `json:"id"`
	Archive string `json:"archive"`
}
