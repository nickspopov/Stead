package localapi

import "time"

// States of Phone.
const (
	PhoneOff     = "off"     // no iPhone is paired and no port is open for one
	PhoneWaiting = "waiting" // the QR code waits for a scan
	PhonePending = "pending" // an iPhone scanned it and waits for the owner's approval
	PhonePaired  = "paired"
	PhoneUnknown = "unknown" // the stored pairing cannot be read or removed; nobody has access
)

// Phone is GET /v1/phone: the one iPhone that may reach the host over the local
// network. The routes are served on the owner's Unix socket only.
type Phone struct {
	State  string `json:"state"`
	Listen string `json:"listen,omitempty"`
	// Code is what the iPhone shows too, while it is pending or paired.
	Code      string     `json:"code,omitempty"`
	PairedAt  *time.Time `json:"paired_at,omitempty"`
	Connected bool       `json:"connected,omitempty"` // it holds a session now
	// Error is why the port is not open, or why the state is unknown.
	Error string `json:"error,omitempty"`
}

// PhonePairRequest is POST /v1/phone/pair. Listen is IP or IP:PORT; empty takes
// the only local network address of the host.
type PhonePairRequest struct {
	Listen string `json:"listen,omitempty"`
}

// PhonePairing is its answer: the text for the QR code, a secret until ExpiresAt.
type PhonePairing struct {
	QR        string    `json:"qr"`
	ExpiresAt time.Time `json:"expires_at"`
}

// PhoneApproveRequest is POST /v1/phone/approve, with the code the owner compared.
type PhoneApproveRequest struct {
	Code string `json:"code"`
}
