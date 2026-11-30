// Package input defines transport-neutral content admitted to the runtime.
package input

type Attachment struct {
	ID    string `json:"id"`
	Name  string `json:"name"`
	MIME  string `json:"mime"`
	Path  string `json:"path,omitempty"`
	Size  int64  `json:"size,omitempty"`
	Error string `json:"error,omitempty"`
}

type SteeringInput struct {
	InputKey    string
	Text        string
	Attachments []Attachment
}
