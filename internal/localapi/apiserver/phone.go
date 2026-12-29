package apiserver

import (
	"errors"
	"net/http"

	"github.com/nickspopov/stead/internal/localapi"
	"github.com/nickspopov/stead/internal/phonegateway"
)

// Phones pairs the iPhone of a host (phonegateway.Service).
type Phones interface {
	Status() localapi.Phone
	Pair(listen string) (localapi.PhonePairing, error)
	Approve(pairing, code string) (localapi.Phone, error)
	Cancel(pairing string) localapi.Phone
	Revoke() (localapi.Phone, error)
}

// phoneRoutes exist only on the owner's Unix socket: neither a browser nor the
// phone itself may see, add or remove a phone.
func phoneRoutes(phones Phones) map[string]handler {
	answer := func(w http.ResponseWriter, value any, err error) error {
		var refused phonegateway.Refusal
		if errors.As(err, &refused) {
			return apiError(http.StatusConflict, localapi.CodeConflict, refused.Error())
		}
		if err != nil {
			return err
		}
		return writeJSON(w, http.StatusOK, value)
	}
	return map[string]handler{
		"GET /v1/phone": func(w http.ResponseWriter, r *http.Request) error {
			return writeJSON(w, http.StatusOK, phones.Status())
		},
		"POST /v1/phone/pair": func(w http.ResponseWriter, r *http.Request) error {
			var request localapi.PhonePairRequest
			if err := decodeStrict(r.Body, &request); err != nil {
				return err
			}
			pairing, err := phones.Pair(request.Listen)
			return answer(w, pairing, err)
		},
		"POST /v1/phone/approve": func(w http.ResponseWriter, r *http.Request) error {
			var request localapi.PhoneApproveRequest
			if err := decodeStrict(r.Body, &request); err != nil {
				return err
			}
			phone, err := phones.Approve(request.Pairing, request.Code)
			return answer(w, phone, err)
		},
		"POST /v1/phone/cancel": func(w http.ResponseWriter, r *http.Request) error {
			var request localapi.PhoneCancelRequest
			if err := decodeStrict(r.Body, &request); err != nil {
				return err
			}
			return writeJSON(w, http.StatusOK, phones.Cancel(request.Pairing))
		},
		"POST /v1/phone/revoke": func(w http.ResponseWriter, r *http.Request) error {
			phone, err := phones.Revoke()
			return answer(w, phone, err)
		},
	}
}
