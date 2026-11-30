package localapi

// MaxContentPageBytes bounds one page of GET …/messages/{mid}/content.
const MaxContentPageBytes = 256 << 10

// Content fields of a history row. code is the python_repl argument of a tool
// call; stdout, stderr, value and error are kernel result fields. For a tool
// result that is not a JSON object, error is the raw result text, as in Step.
const (
	ContentText   = "text"
	ContentCode   = "code"
	ContentStdout = "stdout"
	ContentStderr = "stderr"
	ContentValue  = "value"
	ContentError  = "error"
)

// ContentPage is GET /v1/profiles/{p}/conversations/{id}/messages/{mid}/content?field=&offset=&limit=.
// Offset and NextOffset are byte offsets into the stored UTF-8 value; every
// page ends on a rune boundary. Bytes is the full size; NextOffset is absent on
// the last page.
type ContentPage struct {
	Field      string `json:"field"`
	Offset     int    `json:"offset"`
	Text       string `json:"text"`
	Bytes      int    `json:"bytes"`
	NextOffset *int   `json:"next_offset,omitempty"`
}
